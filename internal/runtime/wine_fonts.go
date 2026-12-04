package runtime

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

const (
	// windowsFontsRegSection is the Wine system.reg section backing
	// HKEY_LOCAL_MACHINE\Software\Microsoft\Windows NT\CurrentVersion\Fonts.
	windowsFontsRegSection = `Software\\Microsoft\\Windows NT\\CurrentVersion\\Fonts`

	// EnvFontsDir and EnvRuntimeFontsDir allow overriding font search paths via environment.
	EnvFontsDir        = "AICL_FONTS_DIR"
	EnvRuntimeFontsDir = "AICR_FONTS_DIR"

	// maxInjectedFonts bounds the number of font files copied into drive_c/windows/Fonts
	// so falling back to large system font directories remains fast and lightweight.
	maxInjectedFonts = 8
)

// FontInjectionReport summarizes TrueType font discovery, copying into drive_c/windows/Fonts,
// Arial fallback mapping (including Bold/Italic/BoldItalic variants), and Windows Fonts registry preparation.
type FontInjectionReport struct {
	FontsDir            string            `json:"fontsDir"`
	InjectedFiles       []string          `json:"injectedFiles,omitempty"`
	SkippedFiles        []string          `json:"skippedFiles,omitempty"`
	ArialMappedFrom     string            `json:"arialMappedFrom,omitempty"`
	ArialVariantSources map[string]string `json:"arialVariantSources,omitempty"`
	RegistryEntries     map[string]string `json:"registryEntries,omitempty"`
	RegistryChanged     bool              `json:"registryChanged"`
	Warnings            []string          `json:"warnings,omitempty"`
}

// preferredArialSourceOrder defines priority order (highest first) when selecting
// a TrueType source to populate drive_c/windows/Fonts/arial.ttf within a directory tier.
var preferredArialSourceOrder = []string{
	"arial.ttf",
	"liberationsans-regular.ttf",
	"notosans-regular.ttf",
	"roboto-regular.ttf",
	"dejavusans.ttf",
	"droidsans.ttf",
	"freesans.ttf",
	"notosanscjk-regular.ttf",
}

// preferredCompanionFonts lists additional common sans/mono/serif TTF fonts worth
// copying alongside the primary Arial font when present in searched directories.
var preferredCompanionFonts = []string{
	"arialbd.ttf",
	"ariali.ttf",
	"arialbi.ttf",
	"liberationsans-bold.ttf",
	"liberationsans-italic.ttf",
	"liberationsans-bolditalic.ttf",
	"liberationserif-regular.ttf",
	"liberationmono-regular.ttf",
	"notosans-bold.ttf",
	"notosans-italic.ttf",
	"notosans-bolditalic.ttf",
	"roboto-bold.ttf",
	"roboto-italic.ttf",
	"roboto-bolditalic.ttf",
	"droidsans-bold.ttf",
	"droidsansmono.ttf",
	"dejavusans-bold.ttf",
	"dejavusans-oblique.ttf",
	"dejavusans-boldoblique.ttf",
	"dejavusansmono.ttf",
}

// preferredArialVariantCandidates defines ordered source preferences for Arial style variants.
var preferredArialVariantCandidates = map[string][]string{
	"arialbd.ttf": {
		"arialbd.ttf",
		"liberationsans-bold.ttf",
		"notosans-bold.ttf",
		"roboto-bold.ttf",
		"dejavusans-bold.ttf",
		"droidsans-bold.ttf",
		"freesansbold.ttf",
	},
	"ariali.ttf": {
		"ariali.ttf",
		"liberationsans-italic.ttf",
		"notosans-italic.ttf",
		"roboto-italic.ttf",
		"dejavusans-oblique.ttf",
		"freesansoblique.ttf",
		"sourcesanspro-italic.ttf",
		"notoserif-italic.ttf",
	},
	"arialbi.ttf": {
		"arialbi.ttf",
		"liberationsans-bolditalic.ttf",
		"notosans-bolditalic.ttf",
		"roboto-bolditalic.ttf",
		"dejavusans-boldoblique.ttf",
		"freesansboldoblique.ttf",
		"sourcesanspro-bolditalic.ttf",
		"notoserif-bolditalic.ttf",
	},
}

// canonicalArialFilenames normalizes case variants (e.g. Arial.ttf -> arial.ttf)
// to prevent duplicate files in case-sensitive Linux/Android filesystems.
var canonicalArialFilenames = map[string]string{
	"arial.ttf":   "arial.ttf",
	"arialbd.ttf": "arialbd.ttf",
	"ariali.ttf":  "ariali.ttf",
	"arialbi.ttf": "arialbi.ttf",
}

// knownFontRegistryNames maps lowercase font basenames to canonical Windows registry titles.
var knownFontRegistryNames = map[string]string{
	"arial.ttf":                     "Arial (TrueType)",
	"arialbd.ttf":                   "Arial Bold (TrueType)",
	"ariali.ttf":                    "Arial Italic (TrueType)",
	"arialbi.ttf":                   "Arial Bold Italic (TrueType)",
	"liberationsans-regular.ttf":    "Liberation Sans (TrueType)",
	"liberationsans-bold.ttf":       "Liberation Sans Bold (TrueType)",
	"liberationsans-italic.ttf":     "Liberation Sans Italic (TrueType)",
	"liberationsans-bolditalic.ttf": "Liberation Sans Bold Italic (TrueType)",
	"liberationserif-regular.ttf":   "Liberation Serif (TrueType)",
	"liberationmono-regular.ttf":    "Liberation Mono (TrueType)",
	"notosans-regular.ttf":          "Noto Sans (TrueType)",
	"notosans-bold.ttf":             "Noto Sans Bold (TrueType)",
	"notosans-italic.ttf":           "Noto Sans Italic (TrueType)",
	"notosans-bolditalic.ttf":       "Noto Sans Bold Italic (TrueType)",
	"notosanscjk-regular.ttf":       "Noto Sans CJK (TrueType)",
	"roboto-regular.ttf":            "Roboto (TrueType)",
	"roboto-bold.ttf":               "Roboto Bold (TrueType)",
	"roboto-italic.ttf":             "Roboto Italic (TrueType)",
	"roboto-bolditalic.ttf":         "Roboto Bold Italic (TrueType)",
	"droidsans.ttf":                 "Droid Sans (TrueType)",
	"droidsans-bold.ttf":            "Droid Sans Bold (TrueType)",
	"droidsansmono.ttf":             "Droid Sans Mono (TrueType)",
	"dejavusans.ttf":                "DejaVu Sans (TrueType)",
	"dejavusans-bold.ttf":           "DejaVu Sans Bold (TrueType)",
	"dejavusans-oblique.ttf":        "DejaVu Sans Oblique (TrueType)",
	"dejavusans-boldoblique.ttf":    "DejaVu Sans Bold Oblique (TrueType)",
	"dejavusansmono.ttf":            "DejaVu Sans Mono (TrueType)",
	"freesans.ttf":                  "FreeSans (TrueType)",
}

// ResolveFontSearchDirs derives soft-coded primary (env/deps/runtime) and fallback (OS system)
// font directories for a Wine session without hardcoding app sandbox paths.
// Environment lookups for AICL_FONTS_DIR / AICR_FONTS_DIR are case-insensitive.
func ResolveFontSearchDirs(cfg SessionConfig, baseEnv map[string]string) (primary []string, fallback []string) {
	addSplit := func(dst *[]string, raw string) {
		for _, part := range strings.Split(raw, string(os.PathListSeparator)) {
			trimmed := strings.TrimSpace(part)
			if trimmed != "" {
				*dst = append(*dst, filepath.Clean(trimmed))
			}
		}
	}

	if v, ok := lookupExtraEnvCaseInsensitive(cfg.ExtraEnv, EnvFontsDir); ok {
		addSplit(&primary, v)
	}
	if v, ok := lookupExtraEnvCaseInsensitive(cfg.ExtraEnv, EnvRuntimeFontsDir); ok {
		addSplit(&primary, v)
	}
	if v, ok := lookupExtraEnvCaseInsensitive(baseEnv, EnvFontsDir); ok {
		addSplit(&primary, v)
	}
	if v, ok := lookupExtraEnvCaseInsensitive(baseEnv, EnvRuntimeFontsDir); ok {
		addSplit(&primary, v)
	}

	if wineRoot := strings.TrimSpace(cfg.WineRuntimeDir); wineRoot != "" {
		cleanWine := filepath.Clean(wineRoot)
		primary = append(primary,
			filepath.Join(cleanWine, "share", "fonts"),
			filepath.Join(cleanWine, "fonts"),
		)
		if parent := filepath.Dir(cleanWine); parent != "" && parent != "." && parent != string(filepath.Separator) {
			primary = append(primary,
				filepath.Join(parent, "fonts"),
				filepath.Join(parent, "share", "fonts"),
			)
		}
	}

	if prefixDir := strings.TrimSpace(cfg.WinePrefixDir); prefixDir != "" {
		cleanPrefix := filepath.Clean(prefixDir)
		if parent := filepath.Dir(cleanPrefix); parent != "" && parent != "." && parent != string(filepath.Separator) {
			primary = append(primary,
				filepath.Join(parent, "fonts"),
				filepath.Join(parent, "deps", "fonts"),
			)
		}
	}

	if runtime.GOOS != "windows" {
		fallback = append(fallback,
			filepath.Join(string(filepath.Separator)+"system", "fonts"),
			filepath.Join(string(filepath.Separator)+"usr", "share", "fonts"),
		)
	}
	if wineRoot := strings.TrimSpace(cfg.WineRuntimeDir); wineRoot != "" {
		fallback = append(fallback, filepath.Join(filepath.Clean(wineRoot), "share", "wine", "fonts"))
	}

	return dedupePreserveOrder(primary), dedupePreserveOrder(fallback)
}

// extractFontEnvFromSlice extracts AICL_FONTS_DIR and AICR_FONTS_DIR (case-insensitive)
// from an env slice (`KEY=VALUE`) for callers such as InitPrefix.
func extractFontEnvFromSlice(env []string) map[string]string {
	var out map[string]string
	for _, entry := range env {
		eqIdx := strings.IndexByte(entry, '=')
		if eqIdx <= 0 {
			continue
		}
		key := strings.TrimSpace(entry[:eqIdx])
		val := strings.TrimSpace(entry[eqIdx+1:])
		if val == "" {
			continue
		}
		if strings.EqualFold(key, EnvFontsDir) {
			if out == nil {
				out = make(map[string]string, 2)
			}
			out[EnvFontsDir] = val
		} else if strings.EqualFold(key, EnvRuntimeFontsDir) {
			if out == nil {
				out = make(map[string]string, 2)
			}
			out[EnvRuntimeFontsDir] = val
		}
	}
	return out
}

// cleanupBrokenFontSymlinks removes dangling symlinks inside fontsDir so Wine's font
// enumerator never encounters broken links.
func cleanupBrokenFontSymlinks(fontsDir string) {
	entries, err := os.ReadDir(fontsDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		full := filepath.Join(fontsDir, entry.Name())
		linfo, lerr := os.Lstat(full)
		if lerr != nil || linfo.Mode()&os.ModeSymlink == 0 {
			continue
		}
		if st, serr := os.Stat(full); serr != nil || st.IsDir() {
			_ = os.Remove(full)
		}
	}
}

// InjectWineFontsWithFallback attempts to inject fonts from primaryDirs first and only scans
// fallbackDirs when primaryDirs did not supply any TrueType font (and fontsDir has no arial.ttf).
func InjectWineFontsWithFallback(winePrefixDir string, primaryDirs, fallbackDirs []string) (FontInjectionReport, error) {
	report, err := InjectWineFonts(winePrefixDir, primaryDirs)
	if err != nil {
		return report, err
	}
	if len(report.RegistryEntries) > 0 && hasRegularFontFile(filepath.Join(report.FontsDir, "arial.ttf")) {
		return report, nil
	}
	if len(fallbackDirs) == 0 {
		return report, nil
	}
	fbReport, fbErr := InjectWineFonts(winePrefixDir, fallbackDirs)
	if fbErr != nil {
		return report, fbErr
	}
	if len(fbReport.InjectedFiles) > 0 || len(fbReport.RegistryEntries) > len(report.RegistryEntries) {
		return fbReport, nil
	}
	return report, nil
}

// InjectWineFonts copies available TrueType (.ttf) fonts from searchDirs into
// `<winePrefixDir>/drive_c/windows/Fonts` as real files (replacing any symlink to prevent
// broken links and normalizing Arial case variants), guarantees `arial.ttf` and Arial style
// variants (`arialbd.ttf`, `ariali.ttf`, `arialbi.ttf`) are materialized when any TTF is
// available, and returns derived Windows registry entries for `[Software\Microsoft\Windows NT\CurrentVersion\Fonts]`.
func InjectWineFonts(winePrefixDir string, searchDirs []string) (FontInjectionReport, error) {
	cleanedPrefix := strings.TrimSpace(winePrefixDir)
	if cleanedPrefix == "" {
		return FontInjectionReport{}, errors.New("winePrefixDir is required")
	}

	fontsDir := filepath.Join(cleanedPrefix, "drive_c", "windows", "Fonts")
	if err := os.MkdirAll(fontsDir, 0o755); err != nil {
		return FontInjectionReport{}, fmt.Errorf("create drive_c/windows/Fonts: %w", err)
	}
	cleanupBrokenFontSymlinks(fontsDir)

	report := FontInjectionReport{
		FontsDir:        fontsDir,
		RegistryEntries: make(map[string]string),
	}

	discovered := discoverTrueTypeFonts(searchDirs)
	selection := selectFontsToInject(discovered)

	processedTargets := make(map[string]struct{})
	materializeFont := func(srcPath, targetName string) bool {
		if srcPath == "" || targetName == "" {
			return false
		}
		targetLower := strings.ToLower(targetName)
		if _, already := processedTargets[targetLower]; already {
			return true
		}
		processedTargets[targetLower] = struct{}{}

		// Remove stale case-variant duplicates (e.g. Arial.ttf when writing arial.ttf)
		// and replace any symlink at target path with a real regular file.
		removeCaseVariantDuplicates(fontsDir, targetName)
		dstPath := filepath.Join(fontsDir, targetName)
		if err := removeSymlinkIfPresent(dstPath); err != nil {
			report.Warnings = append(report.Warnings, fmt.Sprintf("remove symlink %s: %v", dstPath, err))
			return false
		}
		copied, _, copyErr := copyRuntimeFileIfChanged(srcPath, fontsDir, targetName, 0o644)
		if copyErr != nil {
			report.Warnings = append(report.Warnings, fmt.Sprintf("copy font %s: %v", targetName, copyErr))
			return false
		}
		if copied {
			report.InjectedFiles = append(report.InjectedFiles, targetName)
		} else {
			report.SkippedFiles = append(report.SkippedFiles, targetName)
		}
		return true
	}

	for _, srcPath := range selection.selected {
		targetName := canonicalFontTargetName(filepath.Base(srcPath))
		materializeFont(srcPath, targetName)
	}

	// Ensure arial.ttf and Arial Bold/Italic/BoldItalic variants exist as real regular files.
	if selection.arialSrc != "" {
		if materializeFont(selection.arialSrc, "arial.ttf") {
			report.ArialMappedFrom = filepath.Base(selection.arialSrc)
		}
	}
	if len(selection.variantSources) > 0 {
		report.ArialVariantSources = make(map[string]string, len(selection.variantSources))
		for _, variantTarget := range []string{"arialbd.ttf", "ariali.ttf", "arialbi.ttf"} {
			srcPath := selection.variantSources[variantTarget]
			if srcPath == "" {
				continue
			}
			if materializeFont(srcPath, variantTarget) {
				report.ArialVariantSources[variantTarget] = filepath.Base(srcPath)
			}
		}
	}

	report.RegistryEntries = buildFontRegistryEntriesFromDir(fontsDir)
	if len(report.RegistryEntries) == 0 {
		report.Warnings = append(report.Warnings,
			fmt.Sprintf("no .ttf font files found in search dirs [%s]; drive_c/windows/Fonts has no TrueType fonts", strings.Join(searchDirs, ", ")))
	}
	return report, nil
}

// EnsureWineFontsRegistry idempotently writes `[Software\\Microsoft\\Windows NT\\CurrentVersion\\Fonts]`
// entries into `<winePrefix>/system.reg`. When entries is nil/empty, it derives entries from
// existing regular `.ttf`/`.otf` files inside `<winePrefix>/drive_c/windows/Fonts`.
func EnsureWineFontsRegistry(winePrefix string, entries map[string]string) (bool, error) {
	cleaned := strings.TrimSpace(winePrefix)
	if cleaned == "" {
		return false, errors.New("winePrefix is required")
	}

	resolvedEntries := make(map[string]string, len(entries))
	for k, v := range entries {
		tk := strings.TrimSpace(k)
		tv := strings.TrimSpace(v)
		if tk != "" && tv != "" {
			resolvedEntries[tk] = tv
		}
	}
	if len(resolvedEntries) == 0 {
		fontsDir := filepath.Join(cleaned, "drive_c", "windows", "Fonts")
		resolvedEntries = buildFontRegistryEntriesFromDir(fontsDir)
	}
	if len(resolvedEntries) == 0 {
		return false, nil
	}

	if err := os.MkdirAll(cleaned, 0o755); err != nil {
		return false, fmt.Errorf("create wineprefix dir: %w", err)
	}
	regPath := filepath.Join(cleaned, "system.reg")

	lineEnding := "\n"
	perm := os.FileMode(0o644)
	var lines []string

	info, err := os.Stat(regPath)
	createdNew := false
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return false, fmt.Errorf("stat system.reg: %w", err)
		}
		createdNew = true
		lines = []string{wineRegFileHeaderVersion2, `;; All keys relative to \\Machine`, ""}
	} else {
		if info.IsDir() {
			return false, fmt.Errorf("system.reg path is a directory: %s", regPath)
		}
		perm = info.Mode().Perm()
		rawBytes, readErr := os.ReadFile(regPath)
		if readErr != nil {
			return false, fmt.Errorf("read system.reg: %w", readErr)
		}
		origContent := string(rawBytes)
		if strings.Contains(origContent, "\r\n") {
			lineEnding = "\r\n"
		}
		normalized := strings.ReplaceAll(origContent, "\r\n", "\n")
		if strings.TrimSpace(normalized) == "" {
			lines = []string{wineRegFileHeaderVersion2, `;; All keys relative to \\Machine`, ""}
		} else {
			lines = strings.Split(normalized, "\n")
		}
	}

	keys := make([]string, 0, len(resolvedEntries))
	for k := range resolvedEntries {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	anyChanged := createdNew
	for _, k := range keys {
		var changed bool
		lines, changed = upsertWineRegStringValue(lines, windowsFontsRegSection, k, resolvedEntries[k])
		if changed {
			anyChanged = true
		}
	}
	if !anyChanged {
		return false, nil
	}

	out := strings.Join(lines, lineEnding)
	if !strings.HasSuffix(out, lineEnding) {
		out += lineEnding
	}

	tmpPath := regPath + ".fonts.tmp"
	if writeErr := os.WriteFile(tmpPath, []byte(out), perm); writeErr != nil {
		return false, fmt.Errorf("write temp system.reg: %w", writeErr)
	}
	if !createdNew && runtime.GOOS != "windows" {
		_ = os.Chmod(tmpPath, perm)
	}
	if renameErr := os.Rename(tmpPath, regPath); renameErr != nil {
		_ = os.Remove(tmpPath)
		return false, fmt.Errorf("replace system.reg: %w", renameErr)
	}
	return true, nil
}

type discoveredFont struct {
	lowerName string
	path      string
	dirOrder  int
}

type fontSelection struct {
	selected       []string
	arialSrc       string
	variantSources map[string]string
}

// discoverTrueTypeFonts traverses searchDirs in priority order, safely following symlinked
// root and child directories while recording resolved real paths to prevent symlink loops.
func discoverTrueTypeFonts(searchDirs []string) []discoveredFont {
	visitedRealDirs := make(map[string]struct{})
	seenLower := make(map[string]struct{})
	out := make([]discoveredFont, 0, 16)

	var walkDir func(dir string, dirIdx int)
	walkDir = func(dir string, dirIdx int) {
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() {
			return
		}
		realDir, evalErr := filepath.EvalSymlinks(dir)
		if evalErr != nil || strings.TrimSpace(realDir) == "" {
			realDir = filepath.Clean(dir)
		} else {
			realDir = filepath.Clean(realDir)
		}
		if _, visited := visitedRealDirs[realDir]; visited {
			return
		}
		visitedRealDirs[realDir] = struct{}{}

		entries, readErr := os.ReadDir(dir)
		if readErr != nil {
			return
		}

		subDirs := make([]string, 0, 4)
		for _, entry := range entries {
			fullPath := filepath.Join(dir, entry.Name())
			st, stErr := os.Stat(fullPath)
			if stErr != nil {
				continue
			}
			if st.IsDir() {
				subDirs = append(subDirs, fullPath)
				continue
			}
			lower := strings.ToLower(entry.Name())
			if !strings.HasSuffix(lower, ".ttf") || st.Size() == 0 {
				continue
			}
			if _, exists := seenLower[lower]; exists {
				continue
			}
			seenLower[lower] = struct{}{}
			out = append(out, discoveredFont{
				lowerName: lower,
				path:      fullPath,
				dirOrder:  dirIdx,
			})
		}

		for _, sub := range subDirs {
			walkDir(sub, dirIdx)
		}
	}

	for dirIdx, rawDir := range searchDirs {
		cleaned := strings.TrimSpace(rawDir)
		if cleaned == "" {
			continue
		}
		walkDir(filepath.Clean(cleaned), dirIdx)
	}
	return out
}

// selectFontsToInject selects fonts honoring search directory priority first (lower dirOrder
// always wins for primary Arial and preferred fonts before inspecting lower-priority directories),
// and resolves Arial Bold/Italic/BoldItalic variant sources with safe fallbacks.
func selectFontsToInject(discovered []discoveredFont) fontSelection {
	if len(discovered) == 0 {
		return fontSelection{}
	}

	// Group discovered fonts by dirOrder (ascending priority).
	byDir := make(map[int][]discoveredFont)
	dirOrders := make([]int, 0, 4)
	for _, f := range discovered {
		if _, exists := byDir[f.dirOrder]; !exists {
			dirOrders = append(dirOrders, f.dirOrder)
		}
		byDir[f.dirOrder] = append(byDir[f.dirOrder], f)
	}
	sort.Ints(dirOrders)

	var selected []string
	pickedSet := make(map[string]struct{})
	addPicked := func(f discoveredFont) {
		if len(selected) >= maxInjectedFonts {
			return
		}
		if _, ok := pickedSet[f.lowerName]; ok {
			return
		}
		pickedSet[f.lowerName] = struct{}{}
		selected = append(selected, f.path)
	}

	familyKeywords := []string{"arial", "liberation", "noto", "roboto", "dejavu", "droid", "sans"}
	var arialSrc string

	for _, dOrd := range dirOrders {
		tier := byDir[dOrd]
		sort.Slice(tier, func(i, j int) bool {
			return tier[i].lowerName < tier[j].lowerName
		})
		tierByLower := make(map[string]discoveredFont, len(tier))
		for _, f := range tier {
			if _, exists := tierByLower[f.lowerName]; !exists {
				tierByLower[f.lowerName] = f
			}
		}

		tierBefore := len(selected)
		// 1. Exact preferred primary sans-serif fonts in this directory tier.
		for _, name := range preferredArialSourceOrder {
			if f, ok := tierByLower[name]; ok {
				if arialSrc == "" {
					arialSrc = f.path
				}
				addPicked(f)
			}
		}
		// 2. Preferred companion weights/families in this directory tier.
		for _, name := range preferredCompanionFonts {
			if f, ok := tierByLower[name]; ok {
				addPicked(f)
			}
		}
		// 3. Keyword-matched fonts in this directory tier (prefer regular non-excluded Latin faces for arialSrc).
		for _, kw := range familyKeywords {
			for _, f := range tier {
				if isExcludedNonLatinScriptFont(f.lowerName) {
					continue
				}
				if strings.Contains(f.lowerName, kw) {
					if arialSrc == "" && !isStyleVariantFontName(f.lowerName) {
						arialSrc = f.path
					}
					addPicked(f)
				}
			}
		}
		// 4. Any remaining non-empty, non-excluded Latin .ttf in this tier if nothing was picked yet from this tier.
		if len(selected) == tierBefore {
			for _, f := range tier {
				if isExcludedNonLatinScriptFont(f.lowerName) {
					continue
				}
				if arialSrc == "" && !isStyleVariantFontName(f.lowerName) {
					arialSrc = f.path
				}
				addPicked(f)
			}
		}
		if arialSrc == "" {
			for _, f := range tier {
				if !isExcludedNonLatinScriptFont(f.lowerName) {
					arialSrc = f.path
					break
				}
			}
		}
	}

	if arialSrc == "" {
		for _, p := range selected {
			if !isExcludedNonLatinScriptFont(strings.ToLower(filepath.Base(p))) {
				arialSrc = p
				break
			}
		}
	}

	// Resolve Arial style variants (Bold / Italic / BoldItalic) by directory priority,
	// using strict style-suffix matching and excluding non-Latin script names (e.g. OldItalic).
	boldSrc := findArialVariantSource(dirOrders, byDir, "arialbd.ttf", isBoldOnlyFontName)
	italicSrc := findArialVariantSource(dirOrders, byDir, "ariali.ttf", isItalicStyleFontName)
	boldItalicSrc := findArialVariantSource(dirOrders, byDir, "arialbi.ttf", isBoldItalicStyleFontName)

	variantSources := make(map[string]string, 3)
	if boldSrc != "" {
		variantSources["arialbd.ttf"] = boldSrc
	} else if arialSrc != "" {
		variantSources["arialbd.ttf"] = arialSrc
	}
	if italicSrc != "" {
		variantSources["ariali.ttf"] = italicSrc
	} else if arialSrc != "" {
		variantSources["ariali.ttf"] = arialSrc
	}
	if boldItalicSrc != "" {
		variantSources["arialbi.ttf"] = boldItalicSrc
	} else if boldSrc != "" {
		variantSources["arialbi.ttf"] = boldSrc
	} else if italicSrc != "" {
		variantSources["arialbi.ttf"] = italicSrc
	} else if arialSrc != "" {
		variantSources["arialbi.ttf"] = arialSrc
	}

	return fontSelection{
		selected:       selected,
		arialSrc:       arialSrc,
		variantSources: variantSources,
	}
}

func findArialVariantSource(
	dirOrders []int,
	byDir map[int][]discoveredFont,
	variantKey string,
	keywordMatch func(lowerName string) bool,
) string {
	candidates := preferredArialVariantCandidates[variantKey]
	for _, dOrd := range dirOrders {
		tier := byDir[dOrd]
		tierByLower := make(map[string]discoveredFont, len(tier))
		for _, f := range tier {
			if _, exists := tierByLower[f.lowerName]; !exists {
				tierByLower[f.lowerName] = f
			}
		}
		for _, name := range candidates {
			if f, ok := tierByLower[name]; ok {
				return f.path
			}
		}
		// Prefer sans-serif matches over serif/other matches within the same directory tier.
		var fallbackMatch string
		for _, f := range tier {
			if !keywordMatch(f.lowerName) {
				continue
			}
			if isSansFamilyFontName(f.lowerName) {
				return f.path
			}
			if fallbackMatch == "" {
				fallbackMatch = f.path
			}
		}
		if fallbackMatch != "" {
			return fallbackMatch
		}
	}
	return ""
}

func isOldItalicScriptFont(lowerName string) bool {
	for _, token := range []string{"olditalic", "old-italic", "old_italic"} {
		offset := 0
		for {
			idx := strings.Index(lowerName[offset:], token)
			if idx < 0 {
				break
			}
			absIdx := offset + idx
			if absIdx == 0 || lowerName[absIdx-1] != 'b' {
				return true
			}
			offset = absIdx + len(token)
		}
	}
	return false
}

func isExcludedNonLatinScriptFont(lowerName string) bool {
	return isOldItalicScriptFont(lowerName) ||
		strings.Contains(lowerName, "emoji") ||
		strings.Contains(lowerName, "symbol") ||
		strings.Contains(lowerName, "dingbat") ||
		strings.Contains(lowerName, "marlett") ||
		strings.Contains(lowerName, "wingding") ||
		strings.Contains(lowerName, "webdings")
}

func isSansFamilyFontName(lowerName string) bool {
	return strings.Contains(lowerName, "sans") ||
		strings.Contains(lowerName, "arial") ||
		strings.Contains(lowerName, "roboto") ||
		strings.Contains(lowerName, "droid") ||
		strings.Contains(lowerName, "liberation") ||
		strings.Contains(lowerName, "dejavu")
}

func isBoldItalicStyleFontName(lowerName string) bool {
	if isExcludedNonLatinScriptFont(lowerName) {
		return false
	}
	if lowerName == "arialbi.ttf" {
		return true
	}
	stem := strings.TrimSuffix(lowerName, filepath.Ext(lowerName))
	for _, suffix := range []string{
		"-bolditalic", "_bolditalic", " bolditalic", "bolditalic",
		"-bold-italic", "_bold_italic", " bold italic",
		"-boldoblique", "_boldoblique", " boldoblique", "boldoblique",
		"-bold-oblique", "_bold_oblique", " bold oblique",
	} {
		if strings.HasSuffix(stem, suffix) {
			return true
		}
	}
	return false
}

func isItalicStyleFontName(lowerName string) bool {
	if isExcludedNonLatinScriptFont(lowerName) || isBoldItalicStyleFontName(lowerName) {
		return false
	}
	if lowerName == "ariali.ttf" {
		return true
	}
	stem := strings.TrimSuffix(lowerName, filepath.Ext(lowerName))
	if strings.Contains(stem, "bold") {
		return false
	}
	for _, suffix := range []string{
		"-italic", "_italic", " italic", "italic",
		"-oblique", "_oblique", " oblique", "oblique",
	} {
		if strings.HasSuffix(stem, suffix) {
			return true
		}
	}
	return false
}

func isBoldOnlyFontName(lowerName string) bool {
	if isExcludedNonLatinScriptFont(lowerName) || isBoldItalicStyleFontName(lowerName) || isItalicStyleFontName(lowerName) {
		return false
	}
	if lowerName == "arialbd.ttf" {
		return true
	}
	stem := strings.TrimSuffix(lowerName, filepath.Ext(lowerName))
	for _, suffix := range []string{"-bold", "_bold", " bold", "bold"} {
		if strings.HasSuffix(stem, suffix) {
			return true
		}
	}
	return false
}

func isStyleVariantFontName(lowerName string) bool {
	return isBoldOnlyFontName(lowerName) ||
		isItalicStyleFontName(lowerName) ||
		isBoldItalicStyleFontName(lowerName)
}

func canonicalFontTargetName(baseName string) string {
	lower := strings.ToLower(baseName)
	if canonical, ok := canonicalArialFilenames[lower]; ok {
		return canonical
	}
	return baseName
}

// removeCaseVariantDuplicates deletes any pre-existing entry in fontsDir whose lowercase name
// matches targetName with different casing (e.g. Arial.ttf when materializing arial.ttf).
func removeCaseVariantDuplicates(fontsDir, targetName string) {
	entries, err := os.ReadDir(fontsDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if name != targetName && strings.EqualFold(name, targetName) {
			_ = os.Remove(filepath.Join(fontsDir, name))
		}
	}
}

func buildFontRegistryEntriesFromDir(fontsDir string) map[string]string {
	entries, err := os.ReadDir(fontsDir)
	if err != nil {
		return nil
	}
	out := make(map[string]string)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		lower := strings.ToLower(name)
		if !strings.HasSuffix(lower, ".ttf") && !strings.HasSuffix(lower, ".otf") {
			continue
		}
		full := filepath.Join(fontsDir, name)
		st, stErr := os.Stat(full)
		if stErr != nil || st.IsDir() || st.Size() == 0 {
			continue
		}
		regName := fontRegistryDisplayName(name)
		out[regName] = name
	}
	return out
}

func fontRegistryDisplayName(fileName string) string {
	lower := strings.ToLower(fileName)
	if known, ok := knownFontRegistryNames[lower]; ok {
		return known
	}
	ext := filepath.Ext(fileName)
	stem := strings.TrimSuffix(fileName, ext)
	stem = strings.TrimSuffix(stem, "-Regular")
	stem = strings.TrimSuffix(stem, "_Regular")
	stem = strings.ReplaceAll(stem, "-", " ")
	stem = strings.ReplaceAll(stem, "_", " ")
	stem = strings.Join(strings.Fields(stem), " ")
	if stem == "" {
		stem = fileName
	}
	if strings.EqualFold(ext, ".otf") {
		return stem + " (OpenType)"
	}
	return stem + " (TrueType)"
}

func removeSymlinkIfPresent(path string) error {
	linfo, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return os.Remove(path)
	}
	return nil
}

func hasRegularFontFile(path string) bool {
	linfo, err := os.Lstat(path)
	if err != nil || linfo.Mode()&os.ModeSymlink != 0 || linfo.IsDir() {
		return false
	}
	return linfo.Size() > 0
}

func hasExistingSystemReg(winePrefixDir string) bool {
	info, err := os.Stat(filepath.Join(strings.TrimSpace(winePrefixDir), "system.reg"))
	return err == nil && !info.IsDir()
}
