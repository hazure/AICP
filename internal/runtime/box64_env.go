package runtime

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

const (
	// TranslatorBox64 selects Box64 / wowbox64.dll translation (the sole supported translator).
	TranslatorBox64 = "box64"

	// EnvTranslatorMode selects the translator backend via environment ("box64").
	EnvTranslatorMode = "AICR_TRANSLATOR"

	// EnvBox64Dir optionally supplies the unpacked Box64 runtime / DLL directory.
	EnvBox64Dir = "AICR_BOX64_DIR"
)

// DefaultBox64DLLNames lists the WoW64 Box64 PE DLL required when running x86 payloads via Box64.
var DefaultBox64DLLNames = []string{box64DefaultX86DLL}

// DefaultARM64ECDLLNames lists the ARM64EC PE emulator DLL required by ARM64EC Wine (`load_arm64ec_module`)
// when running 64-bit x86-64 (AMD64) Windows executables such as AliceInCradle.exe.
var DefaultARM64ECDLLNames = []string{arm64ecDefaultAMD64DLL}

// DefaultBox64EnvDefaults provides conservative, deterministic BOX64_* tuning defaults
// unless explicitly overridden by BaseEnv, Box64Overrides, or Session.ExtraEnv.
var DefaultBox64EnvDefaults = map[string]string{
	"BOX64_DYNAREC":           "1",
	"BOX64_DYNAREC_BIGBLOCK":  "1",
	"BOX64_DYNAREC_SAFEFLAGS": "1",
	"BOX64_DYNAREC_STRONGMEM": "1",
	"BOX64_MMAP32":            "1",
	"BOX64_LOG":               "0",
	"BOX64_NOBANNER":          "1",
}

// Box64EnvOptions configures environment construction for Box64 + Wine sessions.
type Box64EnvOptions struct {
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
	Box64Dir       string
	Box64Overrides map[string]string
}

// Box64MountReport summarizes idempotent wowbox64.dll and libarm64ecfex.dll mounting into
// system32 and wine aarch64-windows.
type Box64MountReport struct {
	CopiedCount    int      `json:"copiedCount"`
	SkippedCount   int      `json:"skippedCount"`
	MountedDLLs    []string `json:"mountedDlls,omitempty"`
	WowBox64Sha8   string   `json:"wowBox64Sha8,omitempty"`
	Arm64ecFexSha8 string   `json:"arm64ecFexSha8,omitempty"`
	System32Dir    string   `json:"system32Dir"`
	WineAarch64Dir string   `json:"wineAarch64Dir,omitempty"`
}

// Box64LaunchPrep bundles prepared prefix layout, mounted Box64 assets, registry state, and env.
type Box64LaunchPrep struct {
	Mount           Box64MountReport `json:"mount"`
	RegistryChanged bool             `json:"registryChanged"`
	WaylandChanged  bool             `json:"waylandChanged"`
	Env             *BuiltBionicEnv  `json:"env"`
}

// ResolveTranslatorMode resolves the active translator, which is exclusively Box64.
func ResolveTranslatorMode(_ SessionConfig, _ map[string]string) string {
	return TranslatorBox64
}

// BuildBox64Env builds a sanitized Box64 + Wine environment by reusing BuildBionicEnv,
// switching HODLL to wowbox64.dll, merging Box64 library/executable search paths, and
// injecting BOX64_* defaults + caller overrides cleanly.
func BuildBox64Env(opts Box64EnvOptions) (*BuiltBionicEnv, error) {
	built, err := BuildBionicEnv(BionicEnvOptions{
		Session:        opts.Session,
		GPU:            opts.GPU,
		BaseEnv:        opts.BaseEnv,
		WineDebug:      opts.WineDebug,
		DXVKHUD:        opts.DXVKHUD,
		VulkanShimDir:  opts.VulkanShimDir,
		XDGRuntimeDir:  opts.XDGRuntimeDir,
		WaylandDisplay: opts.WaylandDisplay,
		SelfLibDir:     opts.SelfLibDir,
		ExtraLibsDir:   opts.ExtraLibsDir,
		WineLoaderPath: opts.WineLoaderPath,
		WineServerPath: opts.WineServerPath,
	})
	if err != nil {
		return nil, err
	}

	env := built.EnvMap
	// Ensure WoW64 x86 translator DLL defaults to wowbox64.dll unless explicitly overridden.
	if !hasExtraEnvKey(opts.Session.ExtraEnv, "HODLL") {
		env["HODLL"] = box64DefaultX86DLL
	}

	if existing := filterLegacyPathSegments(env["BOX64_LD_LIBRARY_PATH"]); existing != "" {
		env["BOX64_LD_LIBRARY_PATH"] = existing
	} else {
		delete(env, "BOX64_LD_LIBRARY_PATH")
	}
	if existing := filterLegacyPathSegments(env["BOX64_PATH"]); existing != "" {
		env["BOX64_PATH"] = existing
	} else {
		delete(env, "BOX64_PATH")
	}

	box64Dir := strings.TrimSpace(opts.Box64Dir)
	if box64Dir == "" {
		box64Dir = strings.TrimSpace(opts.Session.Box64Dir)
	}
	if box64Dir == "" && opts.Session.ExtraEnv != nil {
		box64Dir = strings.TrimSpace(opts.Session.ExtraEnv[EnvBox64Dir])
	}
	if box64Dir == "" && opts.BaseEnv != nil {
		box64Dir = strings.TrimSpace(opts.BaseEnv[EnvBox64Dir])
	}
	if box64Dir != "" {
		cleanedBox64 := filepath.Clean(box64Dir)
		pathCandidates := []string{cleanedBox64}
		if binSub := filepath.Join(cleanedBox64, "bin"); dirExists(binSub) {
			pathCandidates = append(pathCandidates, binSub)
		}
		// Keep Wine's bin directory first in PATH while exposing Box64 executables.
		env["PATH"] = prependUniquePaths(nil, env["PATH"]+string(os.PathListSeparator)+strings.Join(pathCandidates, string(os.PathListSeparator)))

		ldCandidates := []string{cleanedBox64}
		if libSub := filepath.Join(cleanedBox64, "lib"); dirExists(libSub) {
			ldCandidates = append(ldCandidates, libSub)
		}
		// Keep VulkanShimDir + Wine lib dirs ahead of Box64 in LD_LIBRARY_PATH, while
		// prioritizing Box64 directories inside BOX64_LD_LIBRARY_PATH.
		env["LD_LIBRARY_PATH"] = prependUniquePaths(nil, env["LD_LIBRARY_PATH"]+string(os.PathListSeparator)+strings.Join(ldCandidates, string(os.PathListSeparator)))
		env["BOX64_LD_LIBRARY_PATH"] = prependUniquePaths(ldCandidates, env["BOX64_LD_LIBRARY_PATH"])
	}

	// Inject default BOX64_* tuning flags only when not already set by BaseEnv or ExtraEnv.
	for k, v := range DefaultBox64EnvDefaults {
		if strings.TrimSpace(env[k]) == "" {
			env[k] = v
		}
	}

	// Apply explicit Box64Overrides (highest precedence for BOX64_* tuning keys).
	for k, v := range opts.Box64Overrides {
		trimmedKey := strings.TrimSpace(k)
		if trimmedKey == "" || isStrippedLegacyEnvKey(trimmedKey) {
			continue
		}
		if strings.HasPrefix(strings.ToUpper(trimmedKey), "BOX64_") {
			env[trimmedKey] = v
		}
	}

	// Re-apply ExtraEnv BOX64_* entries so session-level overrides stay authoritative
	// (while merging BOX64_LD_LIBRARY_PATH / BOX64_PATH safely without legacy proot segments).
	for k, v := range opts.Session.ExtraEnv {
		trimmedKey := strings.TrimSpace(k)
		upper := strings.ToUpper(trimmedKey)
		if !strings.HasPrefix(upper, "BOX64_") {
			continue
		}
		if upper == "BOX64_LD_LIBRARY_PATH" || upper == "BOX64_PATH" {
			cleaned := filterLegacyPathSegments(v)
			if cleaned != "" {
				env[upper] = prependUniquePaths(nil, env[upper]+string(os.PathListSeparator)+cleaned)
			}
			continue
		}
		env[trimmedKey] = v
	}

	// Bridge legacy layout setting aliases (BOX64_BIGBLOCK / BOX64_STRONGMEM) to canonical
	// Box64 dynarec variables when canonical keys were not explicitly overridden in ExtraEnv.
	if v, ok := lookupExtraEnvCaseInsensitive(opts.Session.ExtraEnv, "BOX64_BIGBLOCK"); ok &&
		strings.TrimSpace(v) != "" &&
		!hasExtraEnvKey(opts.Session.ExtraEnv, "BOX64_DYNAREC_BIGBLOCK") {
		env["BOX64_DYNAREC_BIGBLOCK"] = strings.TrimSpace(v)
	}
	if v, ok := lookupExtraEnvCaseInsensitive(opts.Session.ExtraEnv, "BOX64_STRONGMEM"); ok &&
		strings.TrimSpace(v) != "" &&
		!hasExtraEnvKey(opts.Session.ExtraEnv, "BOX64_DYNAREC_STRONGMEM") {
		env["BOX64_DYNAREC_STRONGMEM"] = strings.TrimSpace(v)
	}

	// Re-check FreeType after Box64 library directories have been merged into LD_LIBRARY_PATH.
	if !built.FreeTypeFound && box64Dir != "" {
		updatedSearchDirs := collectFreeTypeSearchDirs(env["LD_LIBRARY_PATH"], built.FreeTypeSearchDirs...)
		built.FreeTypeSearchDirs = updatedSearchDirs
		if ftPath, ftFound := CheckFreeTypeLibrary(updatedSearchDirs); ftFound {
			built.FreeTypeFound = true
			built.FreeTypePath = ftPath
			filteredWarnings := make([]string, 0, len(built.Warnings))
			for _, w := range built.Warnings {
				if !strings.HasPrefix(w, freeTypeMissingWarningPrefix) {
					filteredWarnings = append(filteredWarnings, w)
				}
			}
			built.Warnings = filteredWarnings
		} else {
			for i, w := range built.Warnings {
				if strings.HasPrefix(w, freeTypeMissingWarningPrefix) {
					built.Warnings[i] = formatMissingFreeTypeWarning(updatedSearchDirs)
				}
			}
		}
	}

	slice := make([]string, 0, len(env))
	for k, v := range env {
		slice = append(slice, k+"="+v)
	}
	built.EnvSlice = slice
	return built, nil
}

// MountBox64DLLs recursively scans box64Dir (and wineRuntimeDir fallback paths for ARM64EC
// modules) for wowbox64.dll and libarm64ecfex.dll and atomically mounts them into
// `<winePrefixDir>/drive_c/windows/system32` and `<wineRuntimeDir>/lib/wine/aarch64-windows`
// using streaming SHA-256 comparison.
func MountBox64DLLs(box64Dir, winePrefixDir, wineRuntimeDir string) (Box64MountReport, error) {
	return MountBox64AndARM64ECDLLs([]string{box64Dir}, winePrefixDir, wineRuntimeDir)
}

// MountBox64AndARM64ECDLLs scans searchDirs (plus wineRuntimeDir ARM64EC fallback paths) for
// wowbox64.dll and libarm64ecfex.dll and atomically mounts each discovered DLL into
// `<winePrefixDir>/drive_c/windows/system32` and `<wineRuntimeDir>/lib/wine/aarch64-windows`.
func MountBox64AndARM64ECDLLs(searchDirs []string, winePrefixDir, wineRuntimeDir string) (Box64MountReport, error) {
	system32Dir := filepath.Join(winePrefixDir, "drive_c", "windows", "system32")
	report := Box64MountReport{System32Dir: system32Dir}

	wanted := make([]string, 0, len(DefaultBox64DLLNames)+len(DefaultARM64ECDLLNames))
	wanted = append(wanted, DefaultBox64DLLNames...)
	wanted = append(wanted, DefaultARM64ECDLLNames...)

	sources := make(map[string]string, len(wanted))
	for _, dir := range dedupePreserveOrder(searchDirs) {
		if strings.TrimSpace(dir) == "" {
			continue
		}
		found, err := scanMatchingRuntimeFiles(dir, wanted)
		if err != nil {
			return report, err
		}
		for name, path := range found {
			if _, exists := sources[name]; !exists {
				sources[name] = path
			}
		}
	}

	// If libarm64ecfex.dll was packaged inside the Wine runtime tree rather than box64Dir,
	// locate it under lib/wine/aarch64-windows or lib so it is still mounted into system32.
	if _, hasArm64ec := sources[arm64ecDefaultAMD64DLL]; !hasArm64ec && strings.TrimSpace(wineRuntimeDir) != "" {
		wineRoot := filepath.Clean(wineRuntimeDir)
		for _, fallbackDir := range []string{
			filepath.Join(wineRoot, "lib", "wine", "aarch64-windows"),
			filepath.Join(wineRoot, "lib"),
		} {
			found, err := scanMatchingRuntimeFiles(fallbackDir, DefaultARM64ECDLLNames)
			if err != nil {
				return report, err
			}
			if p, ok := found[arm64ecDefaultAMD64DLL]; ok {
				sources[arm64ecDefaultAMD64DLL] = p
				break
			}
		}
	}

	if len(sources) == 0 {
		return report, nil
	}

	if err := os.MkdirAll(system32Dir, 0o755); err != nil {
		return report, err
	}

	var wineAarch64Dir string
	if strings.TrimSpace(wineRuntimeDir) != "" {
		candidate := filepath.Join(wineRuntimeDir, "lib", "wine", "aarch64-windows")
		if mkErr := os.MkdirAll(candidate, 0o755); mkErr == nil {
			wineAarch64Dir = candidate
		}
	}

	for _, dllName := range wanted {
		srcPath, ok := sources[dllName]
		if !ok {
			continue
		}
		copied, srcHash, copyErr := copyRuntimeFileIfChanged(srcPath, system32Dir, dllName, 0)
		if copyErr != nil {
			return report, copyErr
		}
		if strings.EqualFold(dllName, box64DefaultX86DLL) {
			report.WowBox64Sha8 = shortSHA8(srcHash)
		} else if strings.EqualFold(dllName, arm64ecDefaultAMD64DLL) {
			report.Arm64ecFexSha8 = shortSHA8(srcHash)
		}
		if copied {
			report.CopiedCount++
		} else {
			report.SkippedCount++
		}
		report.MountedDLLs = append(report.MountedDLLs, dllName)

		if wineAarch64Dir != "" {
			report.WineAarch64Dir = wineAarch64Dir
			dstWinePath := filepath.Join(wineAarch64Dir, dllName)
			if filepath.Clean(srcPath) == filepath.Clean(dstWinePath) {
				report.SkippedCount++
				continue
			}
			copiedWine, _, wineErr := copyRuntimeFileIfChanged(srcPath, wineAarch64Dir, dllName, 0)
			if wineErr != nil {
				return report, wineErr
			}
			if copiedWine {
				report.CopiedCount++
			} else {
				report.SkippedCount++
			}
		}
	}
	return report, nil
}

func collectEmulatorDLLSearchDirs(box64Dir, extraLibsDir, wineRuntimeDir string) []string {
	candidates := make([]string, 0, 5)
	if cleaned := strings.TrimSpace(box64Dir); cleaned != "" {
		cleaned = filepath.Clean(cleaned)
		candidates = append(candidates, cleaned)
		if fexSibling := filepath.Join(filepath.Dir(cleaned), "fex"); dirExists(fexSibling) {
			candidates = append(candidates, fexSibling)
		}
	}
	if cleaned := strings.TrimSpace(extraLibsDir); cleaned != "" {
		candidates = append(candidates, filepath.Clean(cleaned))
	}
	if cleaned := strings.TrimSpace(wineRuntimeDir); cleaned != "" {
		if fexSibling := filepath.Join(filepath.Dir(filepath.Clean(cleaned)), "fex"); dirExists(fexSibling) {
			candidates = append(candidates, fexSibling)
		}
	}
	return dedupePreserveOrder(candidates)
}

func hasSystem32ARM64ECModule(winePrefixDir string) bool {
	cleaned := strings.TrimSpace(winePrefixDir)
	if cleaned == "" {
		return false
	}
	p := filepath.Join(filepath.Clean(cleaned), "drive_c", "windows", "system32", arm64ecDefaultAMD64DLL)
	info, err := os.Stat(p)
	return err == nil && !info.IsDir() && info.Size() > 0
}

// PrepareBox64Launch prepares a prefix layout, mounts wowbox64.dll, updates Wine Wow64/Wayland
// registries, and constructs the sanitized Box64 + Wine execution environment.
func PrepareBox64Launch(opts Box64EnvOptions) (*Box64LaunchPrep, error) {
	if strings.TrimSpace(opts.Session.WinePrefixDir) == "" {
		return nil, errors.New("winePrefixDir is required")
	}
	if err := EnsureWinePrefixLayout(opts.Session.WinePrefixDir); err != nil {
		return nil, err
	}
	prepExec := PrepareRuntimeExecutables(opts.Session)
	if strings.TrimSpace(opts.WineLoaderPath) == "" && prepExec.WineLoaderPath != "" {
		opts.WineLoaderPath = prepExec.WineLoaderPath
	}
	if strings.TrimSpace(opts.WineServerPath) == "" && prepExec.WineServerPath != "" {
		opts.WineServerPath = prepExec.WineServerPath
	}
	box64Dir := strings.TrimSpace(opts.Box64Dir)
	if box64Dir == "" {
		box64Dir = strings.TrimSpace(opts.Session.Box64Dir)
	}
	mountReport, err := MountBox64DLLs(box64Dir, opts.Session.WinePrefixDir, opts.Session.WineRuntimeDir)
	if err != nil {
		return nil, err
	}
	regChanged, err := EnsureBox64Registry(opts.Session.WinePrefixDir)
	if err != nil {
		return nil, err
	}
	if prepExec.WineIsARM64EC && hasSystem32ARM64ECModule(opts.Session.WinePrefixDir) {
		armChanged, armErr := EnsureARM64ECRegistry(opts.Session.WinePrefixDir)
		if armErr != nil {
			return nil, armErr
		}
		regChanged = regChanged || armChanged
	}
	var wlChanged bool
	if WineHasWaylandDriver(opts.Session.WineRuntimeDir) {
		wlChanged, err = EnsureWaylandDriverRegistry(opts.Session.WinePrefixDir)
		if err != nil {
			return nil, err
		}
	}
	builtEnv, err := BuildBox64Env(opts)
	if err != nil {
		return nil, err
	}
	return &Box64LaunchPrep{
		Mount:           mountReport,
		RegistryChanged: regChanged,
		WaylandChanged:  wlChanged,
		Env:             builtEnv,
	}, nil
}

func hasExtraEnvKey(extra map[string]string, target string) bool {
	_, ok := lookupExtraEnvCaseInsensitive(extra, target)
	return ok
}

func lookupExtraEnvCaseInsensitive(extra map[string]string, target string) (string, bool) {
	if len(extra) == 0 {
		return "", false
	}
	for k, v := range extra {
		if strings.EqualFold(strings.TrimSpace(k), target) {
			return v, true
		}
	}
	return "", false
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func shortSHA8(full string) string {
	if len(full) >= 8 {
		return full[:8]
	}
	return full
}
