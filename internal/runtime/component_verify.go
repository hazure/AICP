package runtime

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ComponentVerifyError indicates a missing, unreadable, or hash-mismatched runtime component
// that must block startup until the user uninstalls and reinstalls the affected component.
type ComponentVerifyError struct {
	ComponentID    string `json:"componentId"`
	RelativePath   string `json:"relativePath"`
	ResolvedPath   string `json:"resolvedPath,omitempty"`
	ExpectedSHA256 string `json:"expectedSha256,omitempty"`
	ActualSHA256   string `json:"actualSha256,omitempty"`
	Reason         string `json:"reason"`
	Action         string `json:"action"`
}

// Error returns a clear operator/user-facing prompt instructing uninstall and reinstall.
func (e *ComponentVerifyError) Error() string {
	switch e.Reason {
	case "missing":
		return fmt.Sprintf(
			"组件 %s 缺少必要文件 (%s)，已阻止启动，请在「下载」页卸载并重新安装该组件",
			e.ComponentID, e.RelativePath,
		)
	case "version_latest_forbidden":
		return fmt.Sprintf(
			"组件 %s 使用了非法的 latest 版本声明，请卸载并重新安装具体版本组件",
			e.ComponentID,
		)
	case "invalid_hash_format":
		return fmt.Sprintf(
			"组件 %s (%s) 清单校验摘要格式无效，已阻止启动，请卸载并重新安装该组件",
			e.ComponentID, e.RelativePath,
		)
	default:
		return fmt.Sprintf(
			"组件 %s (%s) 哈希校验不匹配 (expected=%s actual=%s)，已阻止启动，请在「下载」页卸载并重新安装该组件",
			e.ComponentID,
			e.RelativePath,
			shortSHA8(e.ExpectedSHA256),
			shortSHA8(e.ActualSHA256),
		)
	}
}

// ComponentVerifyReport summarizes active pre-launch component hash verification.
type ComponentVerifyReport struct {
	VerifiedCount int      `json:"verifiedCount"`
	CheckedFiles  []string `json:"checkedFiles,omitempty"`
	Sources       []string `json:"sources,omitempty"`
}

type componentVerifyTarget struct {
	ComponentID  string
	RelativePath string
	BaseDirs     []string
	ExpectedHash string
}

type scopedManifestCheck struct {
	Targets []componentVerifyTarget
	Sources []string
}

// VerifyRuntimeComponents actively verifies SHA-256 digests for runtime components
// configured in SessionConfig, AICR_COMPONENT_MANIFEST, or sidecar checksum files
// inside configured runtime directories before any child process starts.
func VerifyRuntimeComponents(cfg SessionConfig, baseEnv map[string]string) (ComponentVerifyReport, error) {
	var report ComponentVerifyReport

	collected := scopedManifestCheck{}
	manifestPath := strings.TrimSpace(cfg.ComponentManifestPath)
	if manifestPath == "" && cfg.ExtraEnv != nil {
		manifestPath = strings.TrimSpace(cfg.ExtraEnv[EnvComponentManifest])
	}
	if manifestPath == "" && baseEnv != nil {
		manifestPath = strings.TrimSpace(baseEnv[EnvComponentManifest])
	}
	if manifestPath != "" {
		manifestTargets, err := loadComponentManifestTargets(manifestPath, cfg)
		if err != nil {
			return report, err
		}
		collected.Targets = append(collected.Targets, manifestTargets...)
		collected.Sources = append(collected.Sources, "manifest:"+filepath.Base(manifestPath))
	}

	dirScopes := []struct {
		id  string
		dir string
	}{
		{id: "wine", dir: cfg.WineRuntimeDir},
		{id: "box64", dir: cfg.Box64Dir},
		{id: "dxvk", dir: cfg.DXVKDir},
		{id: "dac_layer", dir: cfg.DACLayerDir},
	}
	for _, scope := range dirScopes {
		cleanDir := strings.TrimSpace(scope.dir)
		if cleanDir == "" {
			continue
		}
		sidecarTargets, sourceName, err := loadDirectoryChecksumSidecar(scope.id, cleanDir)
		if err != nil {
			return report, err
		}
		if len(sidecarTargets) > 0 {
			collected.Targets = append(collected.Targets, sidecarTargets...)
			collected.Sources = append(collected.Sources, scope.id+":"+sourceName)
		}
	}

	if len(cfg.ComponentHashes) > 0 {
		keys := make([]string, 0, len(cfg.ComponentHashes))
		for k := range cfg.ComponentHashes {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, rawKey := range keys {
			compID, relPath, baseDirs := resolveExplicitHashScope(rawKey, cfg)
			collected.Targets = append(collected.Targets, componentVerifyTarget{
				ComponentID:  compID,
				RelativePath: relPath,
				BaseDirs:     baseDirs,
				ExpectedHash: cfg.ComponentHashes[rawKey],
			})
		}
		collected.Sources = append(collected.Sources, "session.componentHashes")
	}

	report.Sources = dedupePreserveOrder(collected.Sources)
	if len(collected.Targets) == 0 {
		return report, nil
	}

	seen := make(map[string]string, len(collected.Targets))
	for _, target := range collected.Targets {
		normHash := strings.ToLower(strings.TrimSpace(target.ExpectedHash))
		if !isValidSHA256Hex(normHash) {
			return report, &ComponentVerifyError{
				ComponentID:    target.ComponentID,
				RelativePath:   target.RelativePath,
				ExpectedSHA256: normHash,
				Reason:         "invalid_hash_format",
				Action:         "reinstall",
			}
		}
		resolvedPath, foundErr := resolveTargetFileAcrossRoots(target.BaseDirs, target.RelativePath)
		if foundErr != nil {
			return report, &ComponentVerifyError{
				ComponentID:    target.ComponentID,
				RelativePath:   target.RelativePath,
				ExpectedSHA256: normHash,
				Reason:         "missing",
				Action:         "reinstall",
			}
		}
		if prevHash, ok := seen[resolvedPath]; ok && prevHash == normHash {
			continue
		}
		actualHash, hashErr := streamFileSHA256(resolvedPath)
		if hashErr != nil {
			return report, &ComponentVerifyError{
				ComponentID:    target.ComponentID,
				RelativePath:   target.RelativePath,
				ResolvedPath:   resolvedPath,
				ExpectedSHA256: normHash,
				Reason:         "missing",
				Action:         "reinstall",
			}
		}
		if !strings.EqualFold(actualHash, normHash) {
			return report, &ComponentVerifyError{
				ComponentID:    target.ComponentID,
				RelativePath:   target.RelativePath,
				ResolvedPath:   resolvedPath,
				ExpectedSHA256: normHash,
				ActualSHA256:   actualHash,
				Reason:         "mismatch",
				Action:         "reinstall",
			}
		}
		seen[resolvedPath] = normHash
		report.VerifiedCount++
		report.CheckedFiles = append(report.CheckedFiles, resolvedPath)
	}

	sort.Strings(report.CheckedFiles)
	return report, nil
}

func resolveExplicitHashScope(rawKey string, cfg SessionConfig) (string, string, []string) {
	trimmed := strings.TrimSpace(rawKey)
	if idx := strings.IndexByte(trimmed, ':'); idx > 0 {
		scope := strings.ToLower(strings.TrimSpace(trimmed[:idx]))
		rel := strings.TrimSpace(trimmed[idx+1:])
		if dirs := baseDirsForComponentID(scope, cfg); len(dirs) > 0 {
			return scope, rel, dirs
		}
	}
	baseDirs := allConfiguredComponentDirs(cfg)
	return "runtime", trimmed, baseDirs
}

func baseDirsForComponentID(id string, cfg SessionConfig) []string {
	switch strings.ToLower(strings.TrimSpace(id)) {
	case "box64":
		return nonEmptyDirs(cfg.Box64Dir)
	case "dxvk":
		return nonEmptyDirs(cfg.DXVKDir)
	case "wine", "bionic_wine":
		return nonEmptyDirs(cfg.WineRuntimeDir)
	case "dac_layer", "dac":
		return nonEmptyDirs(cfg.DACLayerDir)
	case "fex", "wine-fex-dlls":
		return nonEmptyDirs(cfg.FEXRootFS)
	case "game":
		return nonEmptyDirs(cfg.GameRootDir)
	default:
		return nil
	}
}

func allConfiguredComponentDirs(cfg SessionConfig) []string {
	return nonEmptyDirs(cfg.Box64Dir, cfg.DXVKDir, cfg.WineRuntimeDir, cfg.DACLayerDir, cfg.GameRootDir)
}

func nonEmptyDirs(candidates ...string) []string {
	out := make([]string, 0, len(candidates))
	seen := make(map[string]struct{}, len(candidates))
	for _, c := range candidates {
		trimmed := strings.TrimSpace(c)
		if trimmed == "" {
			continue
		}
		cleaned := filepath.Clean(trimmed)
		if _, ok := seen[cleaned]; !ok {
			seen[cleaned] = struct{}{}
			out = append(out, cleaned)
		}
	}
	return out
}

func loadComponentManifestTargets(manifestPath string, cfg SessionConfig) ([]componentVerifyTarget, error) {
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return nil, &ComponentVerifyError{
			ComponentID:  "manifest",
			RelativePath: filepath.Base(manifestPath),
			ResolvedPath: manifestPath,
			Reason:       "missing",
			Action:       "reinstall",
		}
	}

	var depsDoc struct {
		Dependencies []struct {
			ID                 string            `json:"id"`
			Version            string            `json:"version"`
			ExpectedFileHashes map[string]string `json:"expectedFileHashes"`
		} `json:"dependencies"`
	}
	if err := json.Unmarshal(raw, &depsDoc); err == nil && len(depsDoc.Dependencies) > 0 {
		var targets []componentVerifyTarget
		for _, dep := range depsDoc.Dependencies {
			id := strings.TrimSpace(dep.ID)
			baseDirs := baseDirsForComponentID(id, cfg)
			if len(baseDirs) == 0 {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(dep.Version), "latest") {
				return nil, &ComponentVerifyError{
					ComponentID: id,
					Reason:      "version_latest_forbidden",
					Action:      "reinstall",
				}
			}
			if len(dep.ExpectedFileHashes) == 0 {
				continue
			}
			keys := make([]string, 0, len(dep.ExpectedFileHashes))
			for rel := range dep.ExpectedFileHashes {
				keys = append(keys, rel)
			}
			sort.Strings(keys)
			for _, rel := range keys {
				targets = append(targets, componentVerifyTarget{
					ComponentID:  id,
					RelativePath: rel,
					BaseDirs:     baseDirs,
					ExpectedHash: dep.ExpectedFileHashes[rel],
				})
			}
		}
		return targets, nil
	}

	rawMap, err := parseHashMapJSON(raw)
	if err != nil {
		return nil, fmt.Errorf("parse component manifest %s: %w", manifestPath, err)
	}
	keys := make([]string, 0, len(rawMap))
	for k := range rawMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	targets := make([]componentVerifyTarget, 0, len(keys))
	for _, k := range keys {
		compID, rel, baseDirs := resolveExplicitHashScope(k, cfg)
		targets = append(targets, componentVerifyTarget{
			ComponentID:  compID,
			RelativePath: rel,
			BaseDirs:     baseDirs,
			ExpectedHash: rawMap[k],
		})
	}
	return targets, nil
}

func loadDirectoryChecksumSidecar(componentID, dir string) ([]componentVerifyTarget, string, error) {
	jsonSidecar := filepath.Join(dir, "component_hashes.json")
	if info, err := os.Stat(jsonSidecar); err == nil && !info.IsDir() {
		raw, readErr := os.ReadFile(jsonSidecar)
		if readErr != nil {
			return nil, "", fmt.Errorf("read %s: %w", jsonSidecar, readErr)
		}
		hashMap, parseErr := parseHashMapJSON(raw)
		if parseErr != nil {
			return nil, "", fmt.Errorf("parse %s: %w", jsonSidecar, parseErr)
		}
		keys := make([]string, 0, len(hashMap))
		for k := range hashMap {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		targets := make([]componentVerifyTarget, 0, len(keys))
		for _, rel := range keys {
			targets = append(targets, componentVerifyTarget{
				ComponentID:  componentID,
				RelativePath: rel,
				BaseDirs:     []string{filepath.Clean(dir)},
				ExpectedHash: hashMap[rel],
			})
		}
		return targets, "component_hashes.json", nil
	}

	for _, name := range []string{"SHA256SUMS", "SHA256SUMS.txt"} {
		sumsPath := filepath.Join(dir, name)
		info, err := os.Stat(sumsPath)
		if err != nil || info.IsDir() {
			continue
		}
		targets, parseErr := parseSHA256SumsFile(componentID, dir, sumsPath)
		if parseErr != nil {
			return nil, "", parseErr
		}
		return targets, name, nil
	}
	return nil, "", nil
}

func parseHashMapJSON(raw []byte) (map[string]string, error) {
	var wrapper struct {
		Version string            `json:"version"`
		Hashes  map[string]string `json:"hashes"`
	}
	if err := json.Unmarshal(raw, &wrapper); err == nil && len(wrapper.Hashes) > 0 {
		if strings.EqualFold(strings.TrimSpace(wrapper.Version), "latest") {
			return nil, errors.New("version must not be latest")
		}
		return wrapper.Hashes, nil
	}
	var flat map[string]string
	if err := json.Unmarshal(raw, &flat); err != nil {
		return nil, err
	}
	if ver, ok := flat["version"]; ok && strings.EqualFold(strings.TrimSpace(ver), "latest") {
		return nil, errors.New("version must not be latest")
	}
	delete(flat, "version")
	return flat, nil
}

func parseSHA256SumsFile(componentID, dir, sumsPath string) ([]componentVerifyTarget, error) {
	f, err := os.Open(sumsPath)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", sumsPath, err)
	}
	defer func() { _ = f.Close() }()

	var targets []componentVerifyTarget
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		hash := strings.TrimSpace(fields[0])
		rel := strings.TrimPrefix(strings.TrimSpace(fields[1]), "./")
		rel = strings.TrimPrefix(rel, "*")
		targets = append(targets, componentVerifyTarget{
			ComponentID:  componentID,
			RelativePath: rel,
			BaseDirs:     []string{filepath.Clean(dir)},
			ExpectedHash: hash,
		})
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scan %s: %w", sumsPath, err)
	}
	return targets, nil
}

func resolveTargetFileAcrossRoots(baseDirs []string, relPath string) (string, error) {
	cleanedRel := strings.ReplaceAll(strings.TrimSpace(relPath), "\\", "/")
	if cleanedRel == "" || strings.HasPrefix(cleanedRel, "/") {
		return "", errors.New("invalid relative component path")
	}
	parts := strings.Split(cleanedRel, "/")
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			return "", errors.New("path traversal blocked")
		}
	}

	for _, root := range baseDirs {
		if strings.TrimSpace(root) == "" {
			continue
		}
		candidate := filepath.Join(append([]string{filepath.Clean(root)}, parts...)...)
		if relCheck, err := filepath.Rel(filepath.Clean(root), candidate); err != nil ||
			relCheck == ".." ||
			strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
			continue
		}
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate, nil
		}
		if len(parts) == 1 {
			if matched, scanErr := scanMatchingRuntimeFiles(root, []string{parts[0]}); scanErr == nil {
				if hit, ok := matched[parts[0]]; ok {
					return hit, nil
				}
			}
		}
	}
	return "", os.ErrNotExist
}

func isValidSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func dedupePreserveOrder(items []string) []string {
	out := make([]string, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, it := range items {
		if it == "" {
			continue
		}
		if _, ok := seen[it]; !ok {
			seen[it] = struct{}{}
			out = append(out, it)
		}
	}
	return out
}
