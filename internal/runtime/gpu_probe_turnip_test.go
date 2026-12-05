package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProbeGPUSelectsBannerWaylandTurnipICD(t *testing.T) {
	tmp := t.TempDir()
	wineDir := filepath.Join(tmp, "bionic_wine")
	icdPath := filepath.Join(wineDir, "share", "vulkan", "icd.d", "banner_wayland_turnip.json")
	if err := os.MkdirAll(filepath.Dir(icdPath), 0o755); err != nil {
		t.Fatalf("mkdir icd dir: %v", err)
	}
	if err := os.WriteFile(icdPath, []byte(`{"ICD":{"library_path":"../../../lib/libvulkan_freedreno_wayland.so"}}`), 0o644); err != nil {
		t.Fatalf("write banner_wayland_turnip.json: %v", err)
	}

	opts := DefaultGpuProbeOptions(wineDir)
	res := ProbeGPU(fakeProbe{
		files: map[string]bool{
			opts.KGSLDeviceCandidates[0]:   true,
			icdPath:                        true,
			opts.SystemVulkanCandidates[0]: true,
		},
	}, opts)

	if res.DriverKind != GpuDriverBionicTurnip {
		t.Fatalf("expected DriverKind=%q, got %+v", GpuDriverBionicTurnip, res)
	}
	if !res.HasKGSL || res.KGSLDevicePath != opts.KGSLDeviceCandidates[0] {
		t.Fatalf("expected HasKGSL=true with KGSLDevicePath=%q, got %+v", opts.KGSLDeviceCandidates[0], res)
	}
	if res.ICDPath != icdPath {
		t.Fatalf("expected ICDPath=%q, got %q", icdPath, res.ICDPath)
	}

	built, err := BuildBionicEnv(BionicEnvOptions{
		Session: SessionConfig{
			WineRuntimeDir: wineDir,
			WinePrefixDir:  filepath.Join(tmp, "prefix"),
		},
		GPU: res,
	})
	if err != nil {
		t.Fatalf("BuildBionicEnv failed: %v", err)
	}
	if built.EnvMap["VK_ICD_FILENAMES"] != icdPath || built.EnvMap["VK_DRIVER_FILES"] != icdPath {
		t.Fatalf("expected VK_ICD_FILENAMES & VK_DRIVER_FILES=%q, got icd=%q driver=%q",
			icdPath, built.EnvMap["VK_ICD_FILENAMES"], built.EnvMap["VK_DRIVER_FILES"])
	}
}

func TestProbeGPUSelectsBannerWaylandTurnipWildcardICD(t *testing.T) {
	tmp := t.TempDir()
	wineDir := filepath.Join(tmp, "bionic_wine")
	icdDir := filepath.Join(wineDir, "share", "vulkan", "icd.d")
	if err := os.MkdirAll(icdDir, 0o755); err != nil {
		t.Fatalf("mkdir icd dir: %v", err)
	}
	a8 := filepath.Join(icdDir, "banner_wayland_turnip_a8xx.json")
	a8Perf := filepath.Join(icdDir, "banner_wayland_turnip_a8xx_perf.json")
	for _, p := range []string{a8, a8Perf} {
		if err := os.WriteFile(p, []byte(`{}`), 0o644); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}

	opts := DefaultGpuProbeOptions(wineDir)
	kgslFile := filepath.Join(tmp, "kgsl-3d0")
	if err := os.WriteFile(kgslFile, nil, 0o600); err != nil {
		t.Fatalf("write fake kgsl: %v", err)
	}
	opts.KGSLDeviceCandidates = []string{kgslFile}

	res := ProbeGPU(OSProbe{}, opts)
	if res.DriverKind != GpuDriverBionicTurnip || !res.HasKGSL || res.ICDPath != a8 {
		t.Fatalf("expected sorted wildcard match %q, got %+v", a8, res)
	}
}

func TestProbeGPUKeepsHasKGSLTrueWhenTurnipICDMissing(t *testing.T) {
	opts := DefaultGpuProbeOptions("/data/local/bionic_wine")
	res := ProbeGPU(fakeProbe{
		files: map[string]bool{
			opts.KGSLDeviceCandidates[0]:   true,
			opts.SystemVulkanCandidates[0]: true,
		},
	}, opts)

	if res.DriverKind != GpuDriverAndroidSystemVulkan {
		t.Fatalf("expected fallback to android-system-vulkan, got %+v", res)
	}
	if !res.HasKGSL || res.KGSLDevicePath != opts.KGSLDeviceCandidates[0] {
		t.Fatalf("expected HasKGSL=true even on fallback when KGSL exists, got %+v", res)
	}
	if strings.Contains(res.Reason, "Non-KGSL") {
		t.Fatalf("expected accurate KGSL-without-ICD reason, got %q", res.Reason)
	}
}

func TestResolveVulkanLoaderTargetPrefersBundledKhronosForTurnip(t *testing.T) {
	tmp := t.TempDir()
	wineLib := filepath.Join(tmp, "bionic_wine", "lib")
	if err := os.MkdirAll(wineLib, 0o755); err != nil {
		t.Fatalf("mkdir wineLib: %v", err)
	}
	khronosLoader := filepath.Join(wineLib, "libvulkan.so.1")

	turnipGPU := GpuProbeResult{
		DriverKind: GpuDriverBionicTurnip,
		HasKGSL:    true,
		ICDPath:    filepath.Join(tmp, "banner_wayland_turnip.json"),
	}
	// Before bundling Khronos loader -> falls back to Android system Vulkan with bundledKhronos=false.
	target, bundled := ResolveVulkanLoaderTarget(turnipGPU, wineLib)
	if bundled || target != DefaultAndroidVulkanLoaderPath {
		t.Fatalf("expected fallback to %q (bundled=false), got target=%q bundled=%v",
			DefaultAndroidVulkanLoaderPath, target, bundled)
	}

	// Once Khronos libvulkan.so.1 is present -> selects bundled loader.
	if err := os.WriteFile(khronosLoader, []byte("ELF"), 0o755); err != nil {
		t.Fatalf("write khronosLoader: %v", err)
	}
	target, bundled = ResolveVulkanLoaderTarget(turnipGPU, wineLib)
	if !bundled || target != khronosLoader {
		t.Fatalf("expected bundled Khronos loader %q (bundled=true), got target=%q bundled=%v",
			khronosLoader, target, bundled)
	}

	// Android system Vulkan mode must not switch to a Turnip Khronos loader.
	sysGPU := GpuProbeResult{
		DriverKind:      GpuDriverAndroidSystemVulkan,
		SystemVulkanLib: DefaultAndroidVulkanLoaderPath,
	}
	target, bundled = ResolveVulkanLoaderTarget(sysGPU, wineLib)
	if bundled || target != DefaultAndroidVulkanLoaderPath {
		t.Fatalf("expected Android system Vulkan %q (bundled=false), got target=%q bundled=%v",
			DefaultAndroidVulkanLoaderPath, target, bundled)
	}
}
