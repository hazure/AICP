package runtime

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// GpuDriverKind identifies the selected Vulkan driver strategy for Bionic Wine.
type GpuDriverKind string

const (
	GpuDriverBionicTurnip        GpuDriverKind = "bionic-turnip"
	GpuDriverAndroidSystemVulkan GpuDriverKind = "android-system-vulkan"
	GpuDriverLavapipe            GpuDriverKind = "lavapipe"
)

// SystemProbe abstracts filesystem and device probing so GPU selection is fully testable.
type SystemProbe interface {
	PathExists(path string) bool
	Glob(pattern string) ([]string, error)
	ReadProperty(name string) string
}

// OSProbe implements SystemProbe against the live host OS.
type OSProbe struct {
	LookupEnv func(string) (string, bool)
}

// PathExists reports whether path exists on disk.
func (p OSProbe) PathExists(path string) bool {
	if path == "" {
		return false
	}
	_, err := os.Stat(path)
	return err == nil
}

// Glob returns matching filesystem paths for pattern.
func (p OSProbe) Glob(pattern string) ([]string, error) {
	return filepath.Glob(pattern)
}

// ReadProperty reads an optional environment/property hint.
func (p OSProbe) ReadProperty(name string) string {
	if p.LookupEnv != nil {
		if v, ok := p.LookupEnv(name); ok {
			return v
		}
	}
	return os.Getenv(name)
}

// GpuProbeOptions holds soft-coded candidate paths for GPU driver probing.
type GpuProbeOptions struct {
	KGSLDeviceCandidates   []string
	TurnipICDCandidates    []string
	SystemVulkanCandidates []string
	VendorVulkanCandidates []string
	LavapipeICDCandidates  []string
	VendorHint             string
}

// DefaultGpuProbeOptions builds soft-coded candidate paths relative to runtimeDir.
func DefaultGpuProbeOptions(runtimeDir string) GpuProbeOptions {
	turnipICDs := []string{}
	lavapipeICDs := []string{}
	if runtimeDir != "" {
		turnipICDs = append(turnipICDs,
			filepath.Join(runtimeDir, "vulkan", "icd.d", "freedreno_icd.aarch64.json"),
			filepath.Join(runtimeDir, "share", "vulkan", "icd.d", "freedreno_icd.aarch64.json"),
			filepath.Join(runtimeDir, "etc", "vulkan", "icd.d", "freedreno_icd.aarch64.json"),
			// Proton/Winlator Bionic Wayland Turnip ICD manifests (e.g. proton-11.0-3-arm64ec.wcp).
			filepath.Join(runtimeDir, "share", "vulkan", "icd.d", "banner_wayland_turnip.json"),
			filepath.Join(runtimeDir, "vulkan", "icd.d", "banner_wayland_turnip.json"),
			filepath.Join(runtimeDir, "etc", "vulkan", "icd.d", "banner_wayland_turnip.json"),
			filepath.Join(runtimeDir, "share", "vulkan", "icd.d", "banner_wayland_turnip_a7xx.json"),
			filepath.Join(runtimeDir, "share", "vulkan", "icd.d", "banner_wayland_turnip*.json"),
			filepath.Join(runtimeDir, "share", "vulkan", "icd.d", "*turnip*.json"),
			filepath.Join(runtimeDir, "vulkan", "icd.d", "*turnip*.json"),
			filepath.Join(runtimeDir, "share", "vulkan", "icd.d", "*freedreno*.json"),
		)
		lavapipeICDs = append(lavapipeICDs,
			filepath.Join(runtimeDir, "vulkan", "icd.d", "lvp_icd.aarch64.json"),
			filepath.Join(runtimeDir, "share", "vulkan", "icd.d", "lvp_icd.aarch64.json"),
			filepath.Join(runtimeDir, "etc", "vulkan", "icd.d", "lvp_icd.aarch64.json"),
		)
	}
	return GpuProbeOptions{
		KGSLDeviceCandidates: []string{filepath.Join(string(filepath.Separator)+"dev", "kgsl-3d0")},
		TurnipICDCandidates:  turnipICDs,
		SystemVulkanCandidates: []string{
			filepath.Join(string(filepath.Separator)+"system", "lib64", "libvulkan.so"),
		},
		VendorVulkanCandidates: []string{
			filepath.Join(string(filepath.Separator)+"vendor", "lib64", "hw", "vulkan.*.so"),
		},
		LavapipeICDCandidates: lavapipeICDs,
	}
}

func resolveFirstMatchingPath(probe SystemProbe, candidates []string) string {
	for _, pattern := range candidates {
		if strings.TrimSpace(pattern) == "" {
			continue
		}
		if strings.ContainsAny(pattern, "*?[") {
			matches, err := probe.Glob(pattern)
			if err == nil && len(matches) > 0 {
				sorted := append([]string(nil), matches...)
				sort.Strings(sorted)
				return sorted[0]
			}
		} else if probe.PathExists(pattern) {
			return pattern
		}
	}
	return ""
}

// ResolveVulkanLoaderTarget selects the shared library target for `.aicl_vulkan_shim/libvulkan.so.1`.
// When an ICD-driven driver (bionic-turnip / lavapipe) is active, Android's system Vulkan loader
// (/system/lib64/libvulkan.so) ignores VK_ICD_FILENAMES / VK_DRIVER_FILES and omits desktop WSI
// extensions such as VK_KHR_wayland_surface. Prefer a bundled Khronos Vulkan loader from searchDirs
// when present, and only fall back to the Android system Vulkan loader otherwise.
func ResolveVulkanLoaderTarget(gpu GpuProbeResult, searchDirs ...string) (string, bool) {
	if gpu.DriverKind == GpuDriverBionicTurnip || gpu.DriverKind == GpuDriverLavapipe {
		for _, rawDir := range searchDirs {
			dir := strings.TrimSpace(rawDir)
			if dir == "" {
				continue
			}
			for _, name := range []string{"libvulkan.so.1", "libvulkan.so"} {
				candidate := filepath.Join(filepath.Clean(dir), name)
				if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
					return candidate, true
				}
			}
		}
	}
	if sys := strings.TrimSpace(gpu.SystemVulkanLib); sys != "" {
		return sys, false
	}
	return DefaultAndroidVulkanLoaderPath, false
}

// GpuProbeResult describes the selected GPU driver and Vulkan ICD path.
type GpuProbeResult struct {
	DriverKind      GpuDriverKind `json:"driverKind"`
	HasKGSL         bool          `json:"hasKgsl"`
	KGSLDevicePath  string        `json:"kgslDevicePath,omitempty"`
	ICDPath         string        `json:"icdPath,omitempty"`
	SystemVulkanLib string        `json:"systemVulkanLib,omitempty"`
	VendorVulkanLib string        `json:"vendorVulkanLib,omitempty"`
	Reason          string        `json:"reason"`
}

// ProbeGPU selects between bionic-turnip (Adreno KGSL), android-system-vulkan (Mali/non-KGSL),
// and lavapipe (software fallback) without any hardcoded absolute paths inside logic.
func ProbeGPU(probe SystemProbe, opts GpuProbeOptions) GpuProbeResult {
	if probe == nil {
		probe = OSProbe{}
	}

	var kgslPath string
	for _, candidate := range opts.KGSLDeviceCandidates {
		if probe.PathExists(candidate) {
			kgslPath = candidate
			break
		}
	}

	if kgslPath != "" {
		turnipICD := resolveFirstMatchingPath(probe, opts.TurnipICDCandidates)
		if turnipICD != "" || len(opts.TurnipICDCandidates) == 0 {
			return GpuProbeResult{
				DriverKind:     GpuDriverBionicTurnip,
				HasKGSL:        true,
				KGSLDevicePath: kgslPath,
				ICDPath:        turnipICD,
				Reason:         "Adreno KGSL device detected; routing to bionic-turnip",
			}
		}
	}

	sysVulkan := resolveFirstMatchingPath(probe, opts.SystemVulkanCandidates)
	vendorVulkan := resolveFirstMatchingPath(probe, opts.VendorVulkanCandidates)
	hasKGSL := kgslPath != ""

	vendor := strings.TrimSpace(opts.VendorHint)
	if vendor == "" {
		vendor = strings.TrimSpace(probe.ReadProperty("AICL_GPU_VENDOR"))
	}
	if sysVulkan != "" {
		reason := "Non-KGSL GPU detected; routing directly to Android system Vulkan"
		if hasKGSL {
			reason = "Adreno KGSL device detected, but no Turnip ICD found; falling back to Android system Vulkan"
		} else if vendor != "" {
			reason = "Non-KGSL GPU (" + vendor + ") detected; routing directly to Android system Vulkan"
		}
		return GpuProbeResult{
			DriverKind:      GpuDriverAndroidSystemVulkan,
			HasKGSL:         hasKGSL,
			KGSLDevicePath:  kgslPath,
			SystemVulkanLib: sysVulkan,
			VendorVulkanLib: vendorVulkan,
			Reason:          reason,
		}
	}

	lavapipeICD := resolveFirstMatchingPath(probe, opts.LavapipeICDCandidates)
	return GpuProbeResult{
		DriverKind:     GpuDriverLavapipe,
		HasKGSL:        hasKGSL,
		KGSLDevicePath: kgslPath,
		ICDPath:        lavapipeICD,
		Reason:         "No hardware Vulkan driver detected; falling back to lavapipe",
	}
}
