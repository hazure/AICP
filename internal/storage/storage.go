// Package storage provides zero-hardcoded-path resolution and cross-platform
// FEX + Wine path normalization (handling POSIX, Windows drive letters, UNC paths,
// traversal defense, and case-insensitive lookup fallback on case-sensitive filesystems).
package storage

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// DefaultGameBaseName mirrors AICL StoragePathProvider's `<Version>-AliceInCradle` convention.
const DefaultGameBaseName = "AliceInCradle"

// PathStyle identifies the syntax family of a given filesystem path.
type PathStyle string

const (
	StylePOSIX      PathStyle = "posix"
	StyleWindows    PathStyle = "windows"
	StyleWindowsUNC PathStyle = "windows_unc"
	StyleRelative   PathStyle = "relative"
)

// ResolverConfig supplies soft-coded roots and optional Wine drive-prefix mappings.
type ResolverConfig struct {
	GamesRoot       string
	ModsRoot        string
	ConfigRoot      string
	LogsRoot        string
	GameBaseName    string
	WineDrivePrefix string // e.g., "Z:"
	WineHostRoot    string // e.g., mapped Linux root corresponding to WineDrivePrefix
}

// PathResolver resolves AICP and AICL storage paths without hardcoded host assumptions.
type PathResolver struct {
	cfg ResolverConfig
}

var (
	drivePrefixRegex  = regexp.MustCompile(`^[A-Za-z]:`)
	invalidSegmentRe  = regexp.MustCompile(`[^A-Za-z0-9._-]`)
	multiUnderscoreRe = regexp.MustCompile(`_+`)
)

// NewPathResolver constructs a PathResolver from soft-coded configuration.
func NewPathResolver(cfg ResolverConfig) *PathResolver {
	if strings.TrimSpace(cfg.GameBaseName) == "" {
		cfg.GameBaseName = DefaultGameBaseName
	}
	return &PathResolver{cfg: cfg}
}

// DetectPathStyle classifies a path as POSIX absolute, Windows drive, Windows UNC, or relative.
func DetectPathStyle(raw string) PathStyle {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return StyleRelative
	}
	if strings.HasPrefix(trimmed, `\\`) || strings.HasPrefix(trimmed, "//") {
		return StyleWindowsUNC
	}
	if drivePrefixRegex.MatchString(trimmed) {
		return StyleWindows
	}
	if strings.HasPrefix(trimmed, "/") {
		return StylePOSIX
	}
	return StyleRelative
}

// CleanCrossPlatform normalizes slashes and lexical dot segments while preserving Windows drive
// prefixes or UNC roots regardless of the host OS compiling/running this binary.
func CleanCrossPlatform(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	style := DetectPathStyle(trimmed)
	slashNorm := strings.ReplaceAll(trimmed, `\`, "/")

	switch style {
	case StyleWindows:
		drive := strings.ToUpper(slashNorm[:2])
		rest := slashNorm[2:]
		if rest == "" {
			return drive + `\`
		}
		isAbs := strings.HasPrefix(rest, "/")
		cleaned := path.Clean("/" + strings.TrimLeft(rest, "/"))
		if !isAbs {
			cleaned = strings.TrimPrefix(path.Clean(rest), "/")
		}
		if isAbs && cleaned == "/" {
			return drive + `\`
		}
		return drive + strings.ReplaceAll(cleaned, "/", `\`)
	case StyleWindowsUNC:
		body := strings.TrimLeft(slashNorm, "/")
		parts := strings.SplitN(body, "/", 3)
		if len(parts) < 2 {
			return `\\` + strings.ReplaceAll(body, "/", `\`)
		}
		serverShare := `\\` + parts[0] + `\` + parts[1]
		if len(parts) == 2 || parts[2] == "" {
			return serverShare
		}
		cleaned := path.Clean("/" + parts[2])
		if cleaned == "/" {
			return serverShare
		}
		return serverShare + strings.ReplaceAll(cleaned, "/", `\`)
	case StylePOSIX:
		return path.Clean(slashNorm)
	default:
		return path.Clean(slashNorm)
	}
}

// JoinCrossPlatform joins base and relative segments preserving the base path's platform style.
func JoinCrossPlatform(base string, elems ...string) (string, error) {
	cleanBase := CleanCrossPlatform(base)
	if cleanBase == "" && len(elems) == 0 {
		return "", fmt.Errorf("empty base path")
	}

	style := DetectPathStyle(cleanBase)
	normElems := make([]string, 0, len(elems))
	for _, el := range elems {
		trimmed := strings.TrimSpace(el)
		if trimmed == "" {
			continue
		}
		if DetectPathStyle(trimmed) != StyleRelative {
			return "", fmt.Errorf("expected relative segment, got absolute path %q", el)
		}
		normElems = append(normElems, strings.ReplaceAll(trimmed, `\`, "/"))
	}

	if cleanBase == "" {
		return path.Clean(strings.Join(normElems, "/")), nil
	}

	switch style {
	case StyleWindows:
		slashBase := strings.ReplaceAll(cleanBase, `\`, "/")
		drive := slashBase[:2]
		rest := slashBase[2:]
		joined := path.Clean(appendSlashJoin(rest, normElems...))
		if joined == "." {
			return drive + `\`, nil
		}
		return drive + strings.ReplaceAll(joined, "/", `\`), nil
	case StyleWindowsUNC:
		slashBase := strings.ReplaceAll(cleanBase, `\`, "/")
		body := strings.TrimLeft(slashBase, "/")
		joined := path.Clean("/" + appendSlashJoin(body, normElems...))
		return `\` + strings.ReplaceAll(joined, "/", `\`), nil
	default:
		return path.Clean(appendSlashJoin(cleanBase, normElems...)), nil
	}
}

func appendSlashJoin(base string, elems ...string) string {
	parts := make([]string, 0, 1+len(elems))
	parts = append(parts, base)
	parts = append(parts, elems...)
	return strings.Join(parts, "/")
}

// ValidateRelativePath verifies that raw is strictly a safe relative path without
// NUL bytes, Windows drive prefixes, UNC roots, or `..` traversal segments.
func ValidateRelativePath(raw string) (string, error) {
	if strings.ContainsRune(raw, '\x00') {
		return "", fmt.Errorf("invalid NUL byte in path")
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("relative path is empty")
	}
	if DetectPathStyle(trimmed) != StyleRelative {
		return "", fmt.Errorf("path %q must be relative", raw)
	}
	slashNorm := strings.ReplaceAll(trimmed, `\`, "/")
	cleaned := path.Clean(slashNorm)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", fmt.Errorf("path traversal blocked: %q", raw)
	}
	return cleaned, nil
}

// SanitizeSegment aligns with AICL StoragePathProvider.sanitizePathSegment.
func SanitizeSegment(raw, fallback string) string {
	cleaned := invalidSegmentRe.ReplaceAllString(strings.TrimSpace(raw), "_")
	cleaned = multiUnderscoreRe.ReplaceAllString(cleaned, "_")
	cleaned = strings.Trim(cleaned, "._-")
	if cleaned == "" || cleaned == "." || cleaned == ".." {
		return fallback
	}
	return cleaned
}

// GameDir resolves `<GamesRoot>/<Version>-AliceInCradle` without hardcoding host roots.
func (r *PathResolver) GameDir(version string) (string, error) {
	if strings.TrimSpace(r.cfg.GamesRoot) == "" {
		return "", fmt.Errorf("games root is not configured")
	}
	ver := SanitizeSegment(version, "latest")
	dirName := fmt.Sprintf("%s-%s", ver, r.cfg.GameBaseName)
	return JoinCrossPlatform(r.cfg.GamesRoot, dirName)
}

// ModDir resolves `<ModsRoot>/<subCategory>/<id>`.
func (r *PathResolver) ModDir(subCategory, id string) (string, error) {
	if strings.TrimSpace(r.cfg.ModsRoot) == "" {
		return "", fmt.Errorf("mods root is not configured")
	}
	sub := SanitizeSegment(subCategory, "aicp")
	cleanID := SanitizeSegment(id, "item")
	return JoinCrossPlatform(r.cfg.ModsRoot, sub, cleanID)
}

// ResolveGameRelative resolves a validated relative path inside a game root directory.
func (r *PathResolver) ResolveGameRelative(gameDir, rel string) (string, error) {
	if strings.TrimSpace(gameDir) == "" {
		return "", fmt.Errorf("game directory is empty")
	}
	safeRel, err := ValidateRelativePath(rel)
	if err != nil {
		return "", err
	}
	return JoinCrossPlatform(gameDir, safeRel)
}

// TranslateWineToHost converts a Wine drive path (e.g. `Z:\data\...`) to the configured
// POSIX host root when WineDrivePrefix and WineHostRoot are configured.
func (r *PathResolver) TranslateWineToHost(winePath string) (string, bool, error) {
	prefix := strings.ToUpper(strings.TrimSpace(r.cfg.WineDrivePrefix))
	hostRoot := CleanCrossPlatform(r.cfg.WineHostRoot)
	if prefix == "" || hostRoot == "" {
		return "", false, fmt.Errorf("wine drive mapping is not configured")
	}
	clean := CleanCrossPlatform(winePath)
	if DetectPathStyle(clean) != StyleWindows {
		return "", false, nil
	}
	if !strings.HasPrefix(strings.ToUpper(clean), prefix) {
		return "", false, nil
	}
	rest := strings.TrimLeft(strings.ReplaceAll(clean[len(prefix):], `\`, "/"), "/")
	if rest == "" {
		return hostRoot, true, nil
	}
	mapped, err := JoinCrossPlatform(hostRoot, rest)
	if err != nil {
		return "", false, err
	}
	return mapped, true, nil
}

// TranslateHostToWine converts a POSIX path under WineHostRoot into a Wine drive path.
func (r *PathResolver) TranslateHostToWine(hostPath string) (string, bool, error) {
	prefix := strings.ToUpper(strings.TrimSpace(r.cfg.WineDrivePrefix))
	hostRoot := CleanCrossPlatform(r.cfg.WineHostRoot)
	if prefix == "" || hostRoot == "" {
		return "", false, fmt.Errorf("wine drive mapping is not configured")
	}
	cleanHost := CleanCrossPlatform(hostPath)
	if DetectPathStyle(cleanHost) != StylePOSIX {
		return "", false, nil
	}
	if cleanHost == hostRoot {
		return prefix + `\`, true, nil
	}
	if hostRoot == "/" {
		rel := strings.TrimPrefix(cleanHost, "/")
		return prefix + `\` + strings.ReplaceAll(rel, "/", `\`), true, nil
	}
	if !strings.HasPrefix(cleanHost, hostRoot+"/") {
		return "", false, nil
	}
	rel := strings.TrimPrefix(cleanHost, hostRoot+"/")
	return prefix + `\` + strings.ReplaceAll(rel, "/", `\`), true, nil
}

// ResolveExistingRelative locates rel inside baseDir using exact lookup first and
// controlled case-insensitive segment fallback on case-sensitive POSIX filesystems.
func ResolveExistingRelative(baseDir, rel string) (string, error) {
	safeRel, err := ValidateRelativePath(rel)
	if err != nil {
		return "", err
	}
	cleanBase := filepath.Clean(strings.TrimSpace(baseDir))
	if cleanBase == "" || cleanBase == "." && strings.TrimSpace(baseDir) == "" {
		return "", fmt.Errorf("base directory is empty")
	}

	parts := strings.Split(safeRel, "/")
	exactCandidate := filepath.Join(append([]string{cleanBase}, parts...)...)
	if _, statErr := os.Stat(exactCandidate); statErr == nil {
		return exactCandidate, nil
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return "", fmt.Errorf("stat %q: %w", exactCandidate, statErr)
	}

	// On Windows the OS already ignores case; avoid unnecessary directory scans.
	if runtime.GOOS == "windows" {
		return "", os.ErrNotExist
	}

	cur := cleanBase
	for _, seg := range parts {
		direct := filepath.Join(cur, seg)
		if _, err := os.Stat(direct); err == nil {
			cur = direct
			continue
		}
		entries, err := os.ReadDir(cur)
		if err != nil {
			return "", fmt.Errorf("read directory %q: %w", cur, err)
		}
		matched := ""
		for _, entry := range entries {
			if strings.EqualFold(entry.Name(), seg) {
				matched = entry.Name()
				break
			}
		}
		if matched == "" {
			return "", fmt.Errorf("%w: %s under %s", os.ErrNotExist, seg, cur)
		}
		cur = filepath.Join(cur, matched)
	}
	return cur, nil
}
