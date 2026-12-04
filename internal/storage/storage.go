// Package storage provides zero-hardcoded-path resolution and cross-platform
// Box64 + Wine path normalization (handling POSIX, Windows drive letters, UNC paths,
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
		baseDepth := strings.Trim(rest, "/")
		joined := path.Clean(appendSlashJoin(rest, normElems...))
		if joined == "." || joined == "/" {
			return drive + `\`, nil
		}
		if baseDepth != "" {
			cleanRelCheck := path.Clean(strings.Join(normElems, "/"))
			if cleanRelCheck == ".." || strings.HasPrefix(cleanRelCheck, "../") {
				return "", fmt.Errorf("path traversal blocked beyond base %q", base)
			}
		}
		return drive + strings.ReplaceAll(joined, "/", `\`), nil
	case StyleWindowsUNC:
		slashBase := strings.ReplaceAll(cleanBase, `\`, "/")
		body := strings.TrimLeft(slashBase, "/")
		baseParts := strings.SplitN(body, "/", 3)
		cleanRelCheck := path.Clean(strings.Join(normElems, "/"))
		if cleanRelCheck == ".." || strings.HasPrefix(cleanRelCheck, "../") {
			return "", fmt.Errorf("path traversal blocked beyond UNC share %q", base)
		}
		joined := path.Clean("/" + appendSlashJoin(body, normElems...))
		if len(baseParts) >= 2 {
			sharePrefix := "/" + baseParts[0] + "/" + baseParts[1]
			if joined != sharePrefix && !strings.HasPrefix(joined, sharePrefix+"/") {
				return "", fmt.Errorf("path escapes UNC share %q", base)
			}
		}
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
	ver := SanitizeSegment(version, "unversioned")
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

// MatchManifestEntry compares a manifest entry path (e.g. from _sha.txt) against a target
// filename or relative path using slash normalization and exact case-insensitive basename
// equality to prevent substring collisions (such as Assembly-CSharp-firstpass.dll).
func MatchManifestEntry(entryPath, target string) bool {
	normEntry := strings.ReplaceAll(strings.TrimSpace(entryPath), `\`, "/")
	normTarget := strings.ReplaceAll(strings.TrimSpace(target), `\`, "/")
	if normEntry == "" || normTarget == "" {
		return false
	}
	entryBase := path.Base(normEntry)
	targetBase := path.Base(normTarget)
	if entryBase == "." || entryBase == ".." || entryBase == "/" || targetBase == "." || targetBase == ".." || targetBase == "/" {
		return false
	}
	return strings.EqualFold(entryBase, targetBase)
}

// ResolveHostPath normalizes a user- or config-supplied path for the current host OS,
// translating Wine drive paths (e.g., Z:\...) to POSIX host paths when running off-Windows
// and translating POSIX paths under WineHostRoot to Wine drive paths when running on Windows.
func (r *PathResolver) ResolveHostPath(raw string) (string, error) {
	if strings.ContainsRune(raw, '\x00') {
		return "", fmt.Errorf("invalid NUL byte in path")
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("path is empty")
	}

	style := DetectPathStyle(trimmed)
	switch style {
	case StyleWindows:
		if runtime.GOOS == "windows" {
			return CleanCrossPlatform(trimmed), nil
		}
		if r == nil || strings.TrimSpace(r.cfg.WineHostRoot) == "" || strings.TrimSpace(r.cfg.WineDrivePrefix) == "" {
			return "", fmt.Errorf("cannot resolve Windows/Wine drive path %q on %s without wineDrivePrefix and wineHostRoot", raw, runtime.GOOS)
		}
		mapped, ok, err := r.TranslateWineToHost(trimmed)
		if err != nil {
			return "", err
		}
		if !ok {
			return "", fmt.Errorf("Windows drive path %q does not match configured Wine drive prefix %q", raw, r.cfg.WineDrivePrefix)
		}
		return filepath.Clean(mapped), nil
	case StylePOSIX:
		if runtime.GOOS == "windows" && r != nil && strings.TrimSpace(r.cfg.WineHostRoot) != "" && strings.TrimSpace(r.cfg.WineDrivePrefix) != "" {
			mapped, ok, err := r.TranslateHostToWine(trimmed)
			if err != nil {
				return "", err
			}
			if ok {
				return mapped, nil
			}
		}
		return filepath.FromSlash(CleanCrossPlatform(trimmed)), nil
	case StyleWindowsUNC:
		return CleanCrossPlatform(trimmed), nil
	default:
		clean := CleanCrossPlatform(trimmed)
		return filepath.FromSlash(clean), nil
	}
}

// ResolveExistingRelative translates baseDir for the active host OS and resolves rel
// using exact lookup first with controlled case-insensitive segment fallback.
func (r *PathResolver) ResolveExistingRelative(baseDir, rel string) (string, error) {
	hostBase, err := r.ResolveHostPath(baseDir)
	if err != nil {
		return "", err
	}
	return ResolveExistingRelative(hostBase, rel)
}

// ResolveTargetPath resolves rel strictly within rootDir: if the path exists (exact or
// case-insensitive fallback), it returns the resolved on-disk path; otherwise it anchors
// existing prefix segments case-insensitively and joins remaining segments within rootDir.
func (r *PathResolver) ResolveTargetPath(rootDir, rel string) (resolved string, exists bool, err error) {
	hostRoot, err := r.ResolveHostPath(rootDir)
	if err != nil {
		return "", false, err
	}
	safeRel, err := ValidateRelativePath(rel)
	if err != nil {
		return "", false, err
	}

	if found, findErr := ResolveExistingRelative(hostRoot, safeRel); findErr == nil {
		return found, true, nil
	} else if !errors.Is(findErr, os.ErrNotExist) {
		return "", false, findErr
	}

	parts := strings.Split(safeRel, "/")
	cur := filepath.Clean(hostRoot)
	for idx, seg := range parts {
		cand := filepath.Join(cur, seg)
		if _, statErr := os.Stat(cand); statErr == nil {
			cur = cand
			continue
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return "", false, fmt.Errorf("stat %q: %w", cand, statErr)
		}

		if runtime.GOOS != "windows" {
			entries, readErr := os.ReadDir(cur)
			if readErr == nil {
				matched := ""
				for _, entry := range entries {
					if strings.EqualFold(entry.Name(), seg) {
						matched = entry.Name()
						break
					}
				}
				if matched != "" {
					cur = filepath.Join(cur, matched)
					continue
				}
			} else if !errors.Is(readErr, os.ErrNotExist) {
				return "", false, fmt.Errorf("read directory %q: %w", cur, readErr)
			}
		}

		rem := filepath.Join(parts[idx:]...)
		joined := filepath.Join(cur, rem)
		if err := ensureContained(filepath.Clean(hostRoot), joined); err != nil {
			return "", false, err
		}
		return joined, false, nil
	}
	if err := ensureContained(filepath.Clean(hostRoot), cur); err != nil {
		return "", false, err
	}
	return cur, true, nil
}

func ensureContained(root, target string) error {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return fmt.Errorf("check containment under %q: %w", root, err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return fmt.Errorf("path %q escapes root %q", target, root)
	}
	return nil
}

// GameLayout describes the resolved on-disk directory layout for an AliceInCradle installation.
type GameLayout struct {
	GameRoot        string
	DataDir         string
	ManagedDir      string
	SHAManifestPath string
	HasSHAManifest  bool
	StubPath        string
	HasStub         bool
	DirectTarget    string
}

// ResolveGameLayout resolves an explicit game root, AliceInCradle_Data dir, Managed dir, or
// target DLL path into a normalized host GameLayout without guessing implicit CWD.
func (r *PathResolver) ResolveGameLayout(explicitTarget, stubName string) (GameLayout, error) {
	if strings.TrimSpace(explicitTarget) == "" {
		return GameLayout{}, fmt.Errorf("target game directory is required")
	}
	hostTarget, err := r.ResolveHostPath(explicitTarget)
	if err != nil {
		return GameLayout{}, err
	}
	info, err := os.Stat(hostTarget)
	if err != nil {
		return GameLayout{}, fmt.Errorf("stat target %q: %w", hostTarget, err)
	}

	layout := GameLayout{}
	if !info.IsDir() {
		layout.DirectTarget = hostTarget
		parent := filepath.Dir(hostTarget)
		if strings.EqualFold(filepath.Base(parent), "Managed") {
			layout.ManagedDir = parent
			grand := filepath.Dir(parent)
			if strings.EqualFold(filepath.Base(grand), "AliceInCradle_Data") {
				layout.DataDir = grand
				layout.GameRoot = filepath.Dir(grand)
			} else {
				layout.DataDir = grand
				layout.GameRoot = grand
			}
		} else if strings.EqualFold(filepath.Base(parent), "AliceInCradle_Data") {
			layout.DataDir = parent
			layout.GameRoot = filepath.Dir(parent)
		} else {
			layout.GameRoot = parent
		}
	} else {
		baseName := filepath.Base(hostTarget)
		switch {
		case strings.EqualFold(baseName, "AliceInCradle_Data"):
			layout.DataDir = hostTarget
			layout.GameRoot = filepath.Dir(hostTarget)
		case strings.EqualFold(baseName, "Managed"):
			layout.ManagedDir = hostTarget
			parent := filepath.Dir(hostTarget)
			if strings.EqualFold(filepath.Base(parent), "AliceInCradle_Data") {
				layout.DataDir = parent
				layout.GameRoot = filepath.Dir(parent)
			} else {
				layout.GameRoot = parent
			}
		default:
			layout.GameRoot = hostTarget
			if dataDir, findErr := ResolveExistingRelative(hostTarget, "AliceInCradle_Data"); findErr == nil {
				layout.DataDir = dataDir
			} else {
				layout.DataDir = filepath.Join(hostTarget, "AliceInCradle_Data")
			}
		}
	}

	if layout.ManagedDir == "" && layout.DataDir != "" {
		if managedDir, findErr := ResolveExistingRelative(layout.DataDir, "Managed"); findErr == nil {
			layout.ManagedDir = managedDir
		} else {
			layout.ManagedDir = filepath.Join(layout.DataDir, "Managed")
		}
	}

	if layout.DataDir != "" {
		if shaPath, findErr := ResolveExistingRelative(layout.DataDir, "StreamingAssets/_sha.txt"); findErr == nil {
			layout.SHAManifestPath = shaPath
			layout.HasSHAManifest = true
		} else if shaPath, findErr := ResolveExistingRelative(layout.DataDir, "_sha.txt"); findErr == nil {
			layout.SHAManifestPath = shaPath
			layout.HasSHAManifest = true
		}
	}
	if !layout.HasSHAManifest && layout.GameRoot != "" {
		if shaPath, findErr := ResolveExistingRelative(layout.GameRoot, "StreamingAssets/_sha.txt"); findErr == nil {
			layout.SHAManifestPath = shaPath
			layout.HasSHAManifest = true
		} else if shaPath, findErr := ResolveExistingRelative(layout.GameRoot, "_sha.txt"); findErr == nil {
			layout.SHAManifestPath = shaPath
			layout.HasSHAManifest = true
		}
	}

	if trimmedStub := strings.TrimSpace(stubName); trimmedStub != "" && layout.GameRoot != "" {
		if stubPath, findErr := ResolveExistingRelative(layout.GameRoot, trimmedStub); findErr == nil {
			layout.StubPath = stubPath
			layout.HasStub = true
		}
	}

	return layout, nil
}

// RollbackRoot returns the isolated rollback metadata directory path inside gameRoot.
func (r *PathResolver) RollbackRoot(gameRoot, patchID string) (string, error) {
	hostRoot, err := r.ResolveHostPath(gameRoot)
	if err != nil {
		return "", err
	}
	base := filepath.Join(hostRoot, ".aicp", "rollback")
	if strings.TrimSpace(patchID) == "" {
		return base, nil
	}
	cleanID := SanitizeSegment(patchID, "patch")
	return filepath.Join(base, cleanID), nil
}
