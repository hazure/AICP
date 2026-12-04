package runtime

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// BionicEnvOptions configures environment construction for Bionic Wine + Box64 + DAC.
type BionicEnvOptions struct {
	Session        SessionConfig
	GPU            GpuProbeResult
	BaseEnv        map[string]string
	WineDebug      string
	DXVKHUD        string
	VulkanShimDir  string
	XDGRuntimeDir  string
	WaylandDisplay string
	SelfLibDir     string
	ExtraLibsDir   string
	WineLoaderPath string
	WineServerPath string
}

// DefaultAndroidVulkanLoaderPath is the Android Bionic system Vulkan loader library path.
const DefaultAndroidVulkanLoaderPath = "/system/lib64/libvulkan.so"

// EnsureVulkanShimDir creates a private directory containing `libvulkan.so.1 -> targetLib`
// so Wine's `winevulkan` can dlopen `libvulkan.so.1` on Android Bionic (which only ships `libvulkan.so`).
func EnsureVulkanShimDir(shimDir, targetLib string) (string, error) {
	cleanedDir := strings.TrimSpace(shimDir)
	if cleanedDir == "" {
		return "", errors.New("vulkan shim dir is required")
	}
	target := strings.TrimSpace(targetLib)
	if target == "" {
		target = DefaultAndroidVulkanLoaderPath
	}
	if err := os.MkdirAll(cleanedDir, 0o755); err != nil {
		return "", fmt.Errorf("create vulkan shim dir: %w", err)
	}
	if chmodErr := os.Chmod(cleanedDir, 0o755); chmodErr != nil {
		return "", fmt.Errorf("chmod vulkan shim dir: %w", chmodErr)
	}
	linkPath := filepath.Join(cleanedDir, "libvulkan.so.1")
	if info, err := os.Lstat(linkPath); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			if existingTarget, readErr := os.Readlink(linkPath); readErr == nil && existingTarget == target {
				return linkPath, nil
			}
		}
		if rmErr := os.RemoveAll(linkPath); rmErr != nil {
			return "", fmt.Errorf("remove stale libvulkan.so.1 entry: %w", rmErr)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("stat libvulkan.so.1: %w", err)
	}
	if err := os.Symlink(target, linkPath); err != nil {
		return "", fmt.Errorf("symlink libvulkan.so.1 -> %s: %w", target, err)
	}
	return linkPath, nil
}

// BuiltBionicEnv holds the sanitized, proot-free environment map and slice for exec.
type BuiltBionicEnv struct {
	EnvMap         map[string]string `json:"envMap"`
	EnvSlice       []string          `json:"-"`
	Warnings       []string          `json:"warnings,omitempty"`
	DisplayCleared bool              `json:"displayCleared"`
}

// BuildBionicEnv builds a pure Bionic Wine + Box64 + DAC environment, completely stripping
// any legacy proot, mini-libs, or glibc variables/path segments.
func BuildBionicEnv(opts BionicEnvOptions) (*BuiltBionicEnv, error) {
	if strings.TrimSpace(opts.Session.WineRuntimeDir) == "" {
		return nil, errors.New("wineRuntimeDir is required")
	}
	if strings.TrimSpace(opts.Session.WinePrefixDir) == "" {
		return nil, errors.New("winePrefixDir is required")
	}

	wineRoot := filepath.Clean(opts.Session.WineRuntimeDir)
	prefixDir := filepath.Clean(opts.Session.WinePrefixDir)
	if opts.Session.GameRootDir != "" {
		if err := ensurePrefixIsolatedFromGame(prefixDir, filepath.Clean(opts.Session.GameRootDir)); err != nil {
			return nil, err
		}
	}

	env := make(map[string]string)
	var warnings []string

	for k, v := range opts.BaseEnv {
		if isStrippedLegacyEnvKey(k) {
			continue
		}
		if k == "PATH" || k == "LD_LIBRARY_PATH" {
			cleaned := filterLegacyPathSegments(v)
			if cleaned != "" {
				env[k] = cleaned
			}
			continue
		}
		env[k] = v
	}

	wineBinDir := filepath.Join(wineRoot, "bin")
	wineLibDir := filepath.Join(wineRoot, "lib")
	wineUnixLibDir := filepath.Join(wineLibDir, "wine", "aarch64-unix")
	wineShareDir := filepath.Join(wineRoot, "share", "wine")
	wineDllAarch64 := filepath.Join(wineLibDir, "wine", "aarch64-windows")
	wineDllBase := filepath.Join(wineLibDir, "wine")

	useDACLayer := strings.EqualFold(strings.TrimSpace(opts.Session.DisplayBackend), DisplayBackendAHBDAC) &&
		strings.TrimSpace(opts.Session.DACLayerDir) != ""
	var dacLayerDir string
	if useDACLayer {
		dacLayerDir = filepath.Clean(opts.Session.DACLayerDir)
	}

	ldPrefixes := make([]string, 0, 6)
	if shimDir := strings.TrimSpace(opts.VulkanShimDir); shimDir != "" {
		ldPrefixes = append(ldPrefixes, filepath.Clean(shimDir))
	}
	ldPrefixes = append(ldPrefixes, wineLibDir, wineUnixLibDir)
	if dacLayerDir != "" {
		ldPrefixes = append(ldPrefixes, dacLayerDir)
	}
	if selfDir := strings.TrimSpace(opts.SelfLibDir); selfDir != "" {
		ldPrefixes = append(ldPrefixes, filepath.Clean(selfDir))
	}
	extraLibsDir := strings.TrimSpace(opts.ExtraLibsDir)
	if extraLibsDir == "" && opts.Session.ExtraEnv != nil {
		extraLibsDir = strings.TrimSpace(opts.Session.ExtraEnv["AICL_EXTRA_LIBS_DIR"])
	}
	if extraLibsDir != "" {
		ldPrefixes = append(ldPrefixes, filepath.Clean(extraLibsDir))
	}

	wineLoader := strings.TrimSpace(opts.WineLoaderPath)
	if wineLoader == "" {
		wineLoader = filepath.Join(wineBinDir, "wine")
	} else {
		wineLoader = filepath.Clean(wineLoader)
	}
	wineServer := strings.TrimSpace(opts.WineServerPath)
	if wineServer == "" {
		wineServer = filepath.Join(wineBinDir, "wineserver")
	} else {
		wineServer = filepath.Clean(wineServer)
	}

	dllPaths := []string{wineDllAarch64}
	for _, optionalArch := range []string{"x86_64-windows", "i386-windows"} {
		candidate := filepath.Join(wineDllBase, optionalArch)
		if dirExists(candidate) {
			dllPaths = append(dllPaths, candidate)
		}
	}
	dllPaths = append(dllPaths, wineUnixLibDir, wineDllBase)

	env["WINEPREFIX"] = prefixDir
	env["WINELOADER"] = wineLoader
	env["WINESERVER"] = wineServer
	env["WINEDLLPATH"] = prependUniquePaths(dllPaths, "")
	env["WINEDATADIR"] = wineShareDir
	env["WINEDLLOVERRIDES"] = "d3d11,dxgi=n,b;winepulse.drv,winealsa.drv=b"

	wineDebug := strings.TrimSpace(opts.WineDebug)
	if wineDebug == "" {
		wineDebug = "err+all,fixme-all"
	}
	env["WINEDEBUG"] = wineDebug

	env["PATH"] = prependUniquePaths([]string{wineBinDir}, env["PATH"])
	env["LD_LIBRARY_PATH"] = prependUniquePaths(ldPrefixes, env["LD_LIBRARY_PATH"])

	if strings.TrimSpace(env["HOME"]) == "" {
		env["HOME"] = prefixDir
	}
	if strings.TrimSpace(env["TMPDIR"]) == "" {
		env["TMPDIR"] = filepath.Join(prefixDir, "tmp")
	}
	if strings.TrimSpace(env["LANG"]) == "" {
		env["LANG"] = "C.UTF-8"
	}
	if strings.TrimSpace(env["LC_ALL"]) == "" {
		env["LC_ALL"] = "C.UTF-8"
	}
	if xdgDir := strings.TrimSpace(opts.XDGRuntimeDir); xdgDir != "" {
		env["XDG_RUNTIME_DIR"] = filepath.Clean(xdgDir)
	}
	if wlDisp := strings.TrimSpace(opts.WaylandDisplay); wlDisp != "" {
		env["WAYLAND_DISPLAY"] = wlDisp
	}

	env["HODLL"] = box64DefaultX86DLL

	switch opts.GPU.DriverKind {
	case GpuDriverBionicTurnip, GpuDriverLavapipe:
		if opts.GPU.ICDPath != "" {
			env["VK_ICD_FILENAMES"] = opts.GPU.ICDPath
			env["VK_DRIVER_FILES"] = opts.GPU.ICDPath
		} else {
			warnings = append(warnings, fmt.Sprintf("gpu driver %s selected without explicit ICD path", opts.GPU.DriverKind))
		}
	case GpuDriverAndroidSystemVulkan:
		delete(env, "VK_ICD_FILENAMES")
		delete(env, "VK_DRIVER_FILES")
	}

	if dxvkHUD := strings.TrimSpace(opts.DXVKHUD); dxvkHUD != "" {
		env["DXVK_HUD"] = dxvkHUD
	}

	// Inject DAC IPC & fullscreen contract variables for Android :game isolation.
	if opts.Session.SessionID != "" {
		env[EnvDACSessionID] = opts.Session.SessionID
	}
	if opts.Session.DisplaySocketPath != "" {
		env[EnvDACSocket] = opts.Session.DisplaySocketPath
	}
	if opts.Session.InputSocketPath != "" {
		env[EnvDACInputSocket] = opts.Session.InputSocketPath
	}
	if opts.Session.Fullscreen {
		env[EnvDACFullscreen] = "1"
	} else {
		env[EnvDACFullscreen] = "0"
	}
	if opts.Session.Width > 0 {
		env[EnvDACWidth] = strconv.Itoa(opts.Session.Width)
	}
	if opts.Session.Height > 0 {
		env[EnvDACHeight] = strconv.Itoa(opts.Session.Height)
	}
	if useDACLayer {
		env[EnvDACEnable] = "1"
		env[EnvVKInstanceLayers] = prependUniquePaths([]string{DefaultDACLayerName}, env[EnvVKInstanceLayers])
		env[EnvVKLayerPath] = prependUniquePaths([]string{dacLayerDir}, env[EnvVKLayerPath])
		env["VK_ADD_LAYER_PATH"] = prependUniquePaths([]string{dacLayerDir}, env["VK_ADD_LAYER_PATH"])
	}

	for k, v := range opts.Session.ExtraEnv {
		trimmedKey := strings.TrimSpace(k)
		if trimmedKey == "" || isStrippedLegacyEnvKey(trimmedKey) {
			continue
		}
		if trimmedKey == "PATH" {
			cleaned := filterLegacyPathSegments(v)
			if cleaned != "" {
				env["PATH"] = prependUniquePaths([]string{wineBinDir}, env["PATH"]+string(os.PathListSeparator)+cleaned)
			}
			continue
		}
		if trimmedKey == "LD_LIBRARY_PATH" {
			cleaned := filterLegacyPathSegments(v)
			if cleaned != "" {
				env["LD_LIBRARY_PATH"] = prependUniquePaths(ldPrefixes, env["LD_LIBRARY_PATH"]+string(os.PathListSeparator)+cleaned)
			}
			continue
		}
		env[trimmedKey] = v
	}

	// Explicitly ensure X11 DISPLAY is absent so Wine selects winewayland.drv.
	delete(env, "DISPLAY")
	_, stillHasDisplay := env["DISPLAY"]

	slice := make([]string, 0, len(env))
	for k, v := range env {
		slice = append(slice, k+"="+v)
	}

	return &BuiltBionicEnv{
		EnvMap:         env,
		EnvSlice:       slice,
		Warnings:       warnings,
		DisplayCleared: !stillHasDisplay,
	}, nil
}

func isStrippedLegacyEnvKey(key string) bool {
	upper := strings.ToUpper(strings.TrimSpace(key))
	if strings.HasPrefix(upper, "PROOT_") || strings.HasPrefix(upper, "FEX_") {
		return true
	}
	switch upper {
	case "DISPLAY", "LD_PRELOAD", "GLIBC_TUNABLES", "GCONV_PATH", "HODLL64":
		return true
	default:
		return false
	}
}

func filterLegacyPathSegments(raw string) string {
	if raw == "" {
		return ""
	}
	sep := string(os.PathListSeparator)
	parts := strings.Split(raw, sep)
	kept := make([]string, 0, len(parts))
	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			continue
		}
		lower := strings.ToLower(trimmed)
		if strings.Contains(lower, "proot") ||
			strings.Contains(lower, "mini-libs") ||
			strings.Contains(lower, "glibc") {
			continue
		}
		kept = append(kept, trimmed)
	}
	return strings.Join(kept, sep)
}

func prependUniquePaths(prefixes []string, existing string) string {
	sep := string(os.PathListSeparator)
	seen := make(map[string]struct{})
	out := make([]string, 0, len(prefixes)+4)
	for _, p := range prefixes {
		cleaned := strings.TrimSpace(p)
		if cleaned == "" {
			continue
		}
		if _, ok := seen[cleaned]; !ok {
			seen[cleaned] = struct{}{}
			out = append(out, cleaned)
		}
	}
	if existing != "" {
		for _, p := range strings.Split(existing, sep) {
			cleaned := strings.TrimSpace(p)
			if cleaned == "" {
				continue
			}
			if _, ok := seen[cleaned]; !ok {
				seen[cleaned] = struct{}{}
				out = append(out, cleaned)
			}
		}
	}
	return strings.Join(out, sep)
}

func ensurePrefixIsolatedFromGame(prefixDir, gameDir string) error {
	if prefixDir == gameDir {
		return fmt.Errorf("winePrefixDir (%s) must not equal gameRootDir (%s)", prefixDir, gameDir)
	}
	rel1, err1 := filepath.Rel(gameDir, prefixDir)
	if err1 == nil && rel1 != ".." && !strings.HasPrefix(rel1, ".."+string(filepath.Separator)) {
		return fmt.Errorf("winePrefixDir (%s) must not reside inside gameRootDir (%s)", prefixDir, gameDir)
	}
	rel2, err2 := filepath.Rel(prefixDir, gameDir)
	if err2 == nil && rel2 != ".." && !strings.HasPrefix(rel2, ".."+string(filepath.Separator)) {
		return fmt.Errorf("gameRootDir (%s) must not reside inside winePrefixDir (%s)", gameDir, prefixDir)
	}
	return nil
}
