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

// EnvRequireFreeType optionally forces (1/true) or relaxes (0/false) strict FreeType startup validation.
const EnvRequireFreeType = "AICR_REQUIRE_FREETYPE"

// FreeTypeLibraryNames lists the shared library SONAMEs checked for Wine FreeType font support.
var FreeTypeLibraryNames = []string{"libfreetype.so.6", "libfreetype.so"}

const freeTypeMissingWarningPrefix = "freetype library missing:"

// CheckFreeTypeLibrary inspects each directory in searchDirs for libfreetype.so.6 or libfreetype.so.
// Symlinks are resolved via os.Stat so dangling links do not report as available.
func CheckFreeTypeLibrary(searchDirs []string) (string, bool) {
	seen := make(map[string]struct{}, len(searchDirs))
	for _, rawDir := range searchDirs {
		dir := strings.TrimSpace(rawDir)
		if dir == "" {
			continue
		}
		dir = filepath.Clean(dir)
		if _, ok := seen[dir]; ok {
			continue
		}
		seen[dir] = struct{}{}
		for _, name := range FreeTypeLibraryNames {
			candidate := filepath.Join(dir, name)
			if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
				return candidate, true
			}
		}
	}
	return "", false
}

func collectFreeTypeSearchDirs(ldLibraryPath string, extraDirs ...string) []string {
	sep := string(os.PathListSeparator)
	seen := make(map[string]struct{})
	dirs := make([]string, 0, len(extraDirs)+4)
	addDir := func(raw string) {
		cleaned := strings.TrimSpace(raw)
		if cleaned == "" {
			return
		}
		cleaned = filepath.Clean(cleaned)
		if _, ok := seen[cleaned]; !ok {
			seen[cleaned] = struct{}{}
			dirs = append(dirs, cleaned)
		}
	}
	for _, d := range extraDirs {
		addDir(d)
	}
	if ldLibraryPath != "" {
		for _, part := range strings.Split(ldLibraryPath, sep) {
			addDir(part)
		}
	}
	return dirs
}

func formatMissingFreeTypeWarning(searchDirs []string) string {
	return fmt.Sprintf(
		"%s neither libfreetype.so nor libfreetype.so.6 found in searched lib dirs [%s]; Wine font rendering and GUI startup may fail",
		freeTypeMissingWarningPrefix,
		strings.Join(searchDirs, ", "),
	)
}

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
	EnvMap               map[string]string `json:"envMap"`
	EnvSlice             []string          `json:"-"`
	Warnings             []string          `json:"warnings,omitempty"`
	DisplayCleared       bool              `json:"displayCleared"`
	FreeTypeFound        bool              `json:"freeTypeFound"`
	FreeTypePath         string            `json:"freeTypePath,omitempty"`
	FreeTypeSearchDirs   []string          `json:"freeTypeSearchDirs,omitempty"`
	AudioDriverRequested string            `json:"audioDriverRequested,omitempty"`
	AudioDriverEffective string            `json:"audioDriverEffective,omitempty"`
	AudioFallbackReason  string            `json:"audioFallbackReason,omitempty"`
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
	wineX86UnixLibDir := filepath.Join(wineLibDir, "wine", "x86_64-unix")
	hasX86Unix := dirExists(wineX86UnixLibDir)
	if hasX86Unix {
		wineUnixLibDir = wineX86UnixLibDir
	}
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

	dllPaths := make([]string, 0, 5)
	if !hasX86Unix || dirExists(wineDllAarch64) {
		dllPaths = append(dllPaths, wineDllAarch64)
	}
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
	// WINEDLLOVERRIDES is merged deterministically after ExtraEnv & audio driver resolution.
	delete(env, "WINEDLLOVERRIDES")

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

	var extraDLLOverrides string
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
		if strings.EqualFold(trimmedKey, "WINEDLLOVERRIDES") {
			extraDLLOverrides = strings.TrimSpace(v)
			continue
		}
		env[trimmedKey] = v
	}

	audioRes := resolveAudioDriverConfig(opts.Session, opts.BaseEnv, wineRoot, env)
	if len(audioRes.warnings) > 0 {
		warnings = append(warnings, audioRes.warnings...)
	}
	switch audioRes.effective {
	case AudioDriverPulse:
		if !hasExtraEnvKey(opts.Session.ExtraEnv, "PULSE_AUTOSPAWN") && strings.TrimSpace(env["PULSE_AUTOSPAWN"]) == "" {
			env["PULSE_AUTOSPAWN"] = "0"
		}
	case AudioDriverALSA, AudioDriverDisabled:
		delete(env, "PULSE_SERVER")
		delete(env, "PULSE_RUNTIME_PATH")
	}
	env["WINEDLLOVERRIDES"] = mergeWineDLLOverrides(
		"d3d11,dxgi=n,b",
		audioDriverDLLOverrides(audioRes.effective),
		extraDLLOverrides,
	)

	// Explicitly ensure X11 DISPLAY is absent so Wine selects winewayland.drv.
	delete(env, "DISPLAY")
	_, stillHasDisplay := env["DISPLAY"]

	// Verify FreeType shared library availability across bionic_wine lib dirs and active LD_LIBRARY_PATH.
	ftSearchDirs := collectFreeTypeSearchDirs(env["LD_LIBRARY_PATH"], wineLibDir, wineUnixLibDir)
	ftPath, ftFound := CheckFreeTypeLibrary(ftSearchDirs)
	if !ftFound {
		warnings = append(warnings, formatMissingFreeTypeWarning(ftSearchDirs))
	}

	slice := make([]string, 0, len(env))
	for k, v := range env {
		slice = append(slice, k+"="+v)
	}

	return &BuiltBionicEnv{
		EnvMap:               env,
		EnvSlice:             slice,
		Warnings:             warnings,
		DisplayCleared:       !stillHasDisplay,
		FreeTypeFound:        ftFound,
		FreeTypePath:         ftPath,
		FreeTypeSearchDirs:   ftSearchDirs,
		AudioDriverRequested: audioRes.requested,
		AudioDriverEffective: audioRes.effective,
		AudioFallbackReason:  audioRes.fallbackReason,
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

type resolvedAudioConfig struct {
	requested      string
	effective      string
	fallbackReason string
	warnings       []string
}

func resolveAudioDriverConfig(session SessionConfig, baseEnv map[string]string, wineRoot string, env map[string]string) resolvedAudioConfig {
	rawRequested := strings.TrimSpace(session.AudioDriver)
	if rawRequested == "" {
		if v, ok := lookupExtraEnvCaseInsensitive(session.ExtraEnv, EnvAudioDriver); ok && strings.TrimSpace(v) != "" {
			rawRequested = strings.TrimSpace(v)
		} else if v, ok := lookupExtraEnvCaseInsensitive(baseEnv, EnvAudioDriver); ok && strings.TrimSpace(v) != "" {
			rawRequested = strings.TrimSpace(v)
		}
	}

	normalized, valid := normalizeAudioDriverMode(rawRequested)
	if !valid {
		reason := fmt.Sprintf("unsupported audio driver %q; degraded to disabled", rawRequested)
		return resolvedAudioConfig{
			requested:      rawRequested,
			effective:      AudioDriverDisabled,
			fallbackReason: reason,
			warnings:       []string{"audio driver: " + reason},
		}
	}

	res := resolvedAudioConfig{
		requested: normalized,
		effective: normalized,
	}

	switch normalized {
	case AudioDriverDisabled:
		return res
	case AudioDriverALSA:
		if _, ok := probeALSAAvailable(wineRoot, env); !ok {
			res.warnings = append(res.warnings, "audio driver: alsa explicitly selected, but no ALSA config/plugin or winealsa.drv was found; Wine audio output may be silent")
		}
		return res
	case AudioDriverPulse:
		if _, ok := probePulseAudioAvailable(env); !ok {
			reason := "pulse audio requested, but no reachable PULSE_SERVER or PulseAudio socket found; degraded to disabled"
			res.effective = AudioDriverDisabled
			res.fallbackReason = reason
			res.warnings = append(res.warnings, "audio driver: "+reason)
		}
		return res
	case AudioDriverAuto:
		if _, ok := probePulseAudioAvailable(env); ok {
			res.effective = AudioDriverPulse
			return res
		}
		if _, ok := probeALSAAvailable(wineRoot, env); ok {
			res.effective = AudioDriverALSA
			return res
		}
		reason := "auto audio probe found neither reachable PulseAudio service nor ALSA config/plugin/winealsa.drv; degraded to disabled"
		res.effective = AudioDriverDisabled
		res.fallbackReason = reason
		res.warnings = append(res.warnings, "audio driver: "+reason)
		return res
	default:
		res.effective = AudioDriverDisabled
		return res
	}
}

func normalizeAudioDriverMode(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "0", "off", "none", "disabled", "false":
		return AudioDriverDisabled, true
	case "alsa":
		return AudioDriverALSA, true
	case "pulse", "pulseaudio":
		return AudioDriverPulse, true
	case "1", "auto", "true":
		return AudioDriverAuto, true
	default:
		return "", false
	}
}

func audioDriverDLLOverrides(effective string) string {
	switch effective {
	case AudioDriverALSA:
		return "winealsa.drv=b;winepulse.drv=d"
	case AudioDriverPulse:
		return "winepulse.drv=b;winealsa.drv=d"
	default:
		return "winepulse.drv,winealsa.drv=d"
	}
}

// probePulseAudioAvailable reports whether a reachable PulseAudio endpoint is configured via
// PULSE_SERVER (tcp/tcp4/tcp6 host or existing local Unix socket) or an existing runtime socket
// under PULSE_RUNTIME_PATH / XDG_RUNTIME_DIR.
func probePulseAudioAvailable(env map[string]string) (string, bool) {
	if env == nil {
		return "", false
	}
	if rawServer := strings.TrimSpace(env["PULSE_SERVER"]); rawServer != "" {
		lower := strings.ToLower(rawServer)
		for _, tcpPrefix := range []string{"tcp:", "tcp4:", "tcp6:"} {
			if strings.HasPrefix(lower, tcpPrefix) {
				target := strings.TrimSpace(rawServer[len(tcpPrefix):])
				if target != "" {
					return rawServer, true
				}
				return "", false
			}
		}
		if strings.HasPrefix(lower, "unix:") {
			sockPath := strings.TrimSpace(rawServer[len("unix:"):])
			if isExistingSocketPath(sockPath) {
				return sockPath, true
			}
			return "", false
		}
		if filepath.IsAbs(rawServer) {
			if isExistingSocketPath(rawServer) {
				return rawServer, true
			}
			return "", false
		}
		return "", false
	}

	if pulseRun := strings.TrimSpace(env["PULSE_RUNTIME_PATH"]); pulseRun != "" {
		sockPath := filepath.Join(filepath.Clean(pulseRun), "native")
		if isExistingSocketPath(sockPath) {
			return sockPath, true
		}
	}
	if xdgRun := strings.TrimSpace(env["XDG_RUNTIME_DIR"]); xdgRun != "" {
		sockPath := filepath.Join(filepath.Clean(xdgRun), "pulse", "native")
		if isExistingSocketPath(sockPath) {
			return sockPath, true
		}
	}
	return "", false
}

func isExistingSocketPath(path string) bool {
	cleaned := strings.TrimSpace(path)
	if cleaned == "" {
		return false
	}
	info, err := os.Stat(cleaned)
	if err != nil || info.IsDir() {
		return false
	}
	return info.Mode()&os.ModeSocket != 0
}

// probeALSAAvailable checks whether ALSA configuration/plugins or Wine's ALSA driver exist on disk.
func probeALSAAvailable(wineRoot string, env map[string]string) (string, bool) {
	if env != nil {
		if cfgPath := strings.TrimSpace(env["ALSA_CONFIG_PATH"]); cfgPath != "" {
			if info, err := os.Stat(cfgPath); err == nil && !info.IsDir() {
				return cfgPath, true
			}
		}
		if plugDir := strings.TrimSpace(env["ALSA_PLUGIN_DIR"]); plugDir != "" {
			if dirExists(plugDir) {
				return plugDir, true
			}
		}
	}
	cleanedRoot := strings.TrimSpace(wineRoot)
	if cleanedRoot == "" {
		return "", false
	}
	cleanedRoot = filepath.Clean(cleanedRoot)
	candidates := []string{
		filepath.Join(cleanedRoot, "share", "alsa", "alsa.conf"),
		filepath.Join(cleanedRoot, "etc", "asound.conf"),
		filepath.Join(cleanedRoot, "lib", "wine", "x86_64-unix", "winealsa.so"),
		filepath.Join(cleanedRoot, "lib", "wine", "aarch64-unix", "winealsa.so"),
		filepath.Join(cleanedRoot, "lib", "wine", "aarch64-windows", "winealsa.drv"),
		filepath.Join(cleanedRoot, "lib", "wine", "x86_64-windows", "winealsa.drv"),
	}
	for _, cand := range candidates {
		if info, err := os.Stat(cand); err == nil && !info.IsDir() {
			return cand, true
		}
	}
	return "", false
}

// mergeWineDLLOverrides merges semicolon-separated WINEDLLOVERRIDES layers per DLL entry,
// letting later layers update individual DLL modes without clobbering unrelated DLLs.
func mergeWineDLLOverrides(layers ...string) string {
	type overrideEntry struct {
		name string
		mode string
	}
	order := make([]string, 0, 8)
	entries := make(map[string]*overrideEntry, 8)

	for _, layer := range layers {
		for _, segment := range strings.Split(layer, ";") {
			seg := strings.TrimSpace(segment)
			if seg == "" {
				continue
			}
			eqIdx := strings.IndexByte(seg, '=')
			if eqIdx <= 0 {
				continue
			}
			namesPart := seg[:eqIdx]
			mode := strings.TrimSpace(seg[eqIdx+1:])
			for _, rawName := range strings.Split(namesPart, ",") {
				name := strings.TrimSpace(rawName)
				if name == "" {
					continue
				}
				key := strings.ToLower(name)
				if existing, ok := entries[key]; ok {
					existing.mode = mode
				} else {
					order = append(order, key)
					entries[key] = &overrideEntry{name: name, mode: mode}
				}
			}
		}
	}

	if len(order) == 0 {
		return ""
	}

	// Group consecutive DLLs that share the same mode for compact, standard Wine formatting.
	parts := make([]string, 0, len(order))
	var curNames []string
	var curMode string
	for i, key := range order {
		e := entries[key]
		if i == 0 {
			curNames = []string{e.name}
			curMode = e.mode
			continue
		}
		if e.mode == curMode {
			curNames = append(curNames, e.name)
		} else {
			parts = append(parts, strings.Join(curNames, ",")+"="+curMode)
			curNames = []string{e.name}
			curMode = e.mode
		}
	}
	if len(curNames) > 0 {
		parts = append(parts, strings.Join(curNames, ",")+"="+curMode)
	}
	return strings.Join(parts, ";")
}
