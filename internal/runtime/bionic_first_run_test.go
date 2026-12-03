package runtime

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestEnsureWinePrefixLayoutRepairsProotFakeFileAndBrokenSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink test targets Unix/Android Bionic host")
	}

	prefix := t.TempDir()
	dosdevices := filepath.Join(prefix, "dosdevices")
	if err := os.MkdirAll(dosdevices, 0o755); err != nil {
		t.Fatalf("mkdir dosdevices: %v", err)
	}

	// Case 1: PRoot --link2symlink leaves a regular fake file at dosdevices/c:
	cLink := filepath.Join(dosdevices, "c:")
	if err := os.WriteFile(cLink, []byte("fake proot link2symlink payload"), 0o644); err != nil {
		t.Fatalf("write fake c: file: %v", err)
	}

	if err := EnsureWinePrefixLayout(prefix); err != nil {
		t.Fatalf("EnsureWinePrefixLayout failed on fake file: %v", err)
	}

	info, err := os.Lstat(cLink)
	if err != nil {
		t.Fatalf("lstat c: after repair: %v", err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("expected dosdevices/c: to be a real symlink, got mode %v", info.Mode())
	}
	target, err := os.Readlink(cLink)
	if err != nil {
		t.Fatalf("readlink c:: %v", err)
	}
	if target != "../drive_c" {
		t.Fatalf("expected c: symlink target ../drive_c, got %q", target)
	}
	sys32 := filepath.Join(prefix, "drive_c", "windows", "system32")
	if st, err := os.Stat(sys32); err != nil || !st.IsDir() {
		t.Fatalf("expected drive_c/windows/system32 directory to exist, err=%v", err)
	}

	// Case 2: Broken symlink at dosdevices/c:
	if err := os.Remove(cLink); err != nil {
		t.Fatalf("remove c:: %v", err)
	}
	if err := os.Symlink("/nonexistent/broken/drive_c", cLink); err != nil {
		t.Fatalf("create broken symlink: %v", err)
	}
	if err := EnsureWinePrefixLayout(prefix); err != nil {
		t.Fatalf("EnsureWinePrefixLayout failed on broken symlink: %v", err)
	}
	target, err = os.Readlink(cLink)
	if err != nil {
		t.Fatalf("readlink c: after broken repair: %v", err)
	}
	if target != "../drive_c" {
		t.Fatalf("expected repaired c: target ../drive_c, got %q", target)
	}
}

func TestEnsureVulkanShimDirAndBuildBionicEnvLDLibraryPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink test targets Unix/Android Bionic host")
	}

	root := t.TempDir()
	shimDir := filepath.Join(root, "vk_shim")
	linkPath, err := EnsureVulkanShimDir(shimDir, DefaultAndroidVulkanLoaderPath)
	if err != nil {
		t.Fatalf("EnsureVulkanShimDir failed: %v", err)
	}
	if filepath.Base(linkPath) != "libvulkan.so.1" {
		t.Fatalf("unexpected shim link path: %s", linkPath)
	}
	target, err := os.Readlink(linkPath)
	if err != nil {
		t.Fatalf("readlink libvulkan.so.1: %v", err)
	}
	if target != DefaultAndroidVulkanLoaderPath {
		t.Fatalf("expected target %q, got %q", DefaultAndroidVulkanLoaderPath, target)
	}

	wineDir := filepath.Join(root, "bionic_wine")
	prefixDir := filepath.Join(root, "wineprefix")
	built, err := BuildBionicEnv(BionicEnvOptions{
		Session: SessionConfig{
			SessionID:      "vk-shim-test",
			WineRuntimeDir: wineDir,
			WinePrefixDir:  prefixDir,
			ExtraEnv: map[string]string{
				"LD_LIBRARY_PATH": "/custom/extra/lib",
			},
		},
		GPU:           GpuProbeResult{DriverKind: GpuDriverAndroidSystemVulkan},
		VulkanShimDir: shimDir,
	})
	if err != nil {
		t.Fatalf("BuildBionicEnv failed: %v", err)
	}

	ldPath := built.EnvMap["LD_LIBRARY_PATH"]
	wantParts := []string{
		filepath.Clean(shimDir),
		filepath.Join(wineDir, "lib"),
		filepath.Join(wineDir, "lib", "wine", "aarch64-unix"),
		"/custom/extra/lib",
	}
	parts := strings.Split(ldPath, string(os.PathListSeparator))
	for _, want := range wantParts {
		found := false
		for _, p := range parts {
			if p == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("expected LD_LIBRARY_PATH %q to contain %q", ldPath, want)
		}
	}
	if parts[0] != filepath.Clean(shimDir) {
		t.Fatalf("expected vulkan shim dir %q to be first in LD_LIBRARY_PATH, got %q", shimDir, ldPath)
	}
}

func TestInitPrefixRepairsPrefixLayoutEvenWhenConverged(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink test targets Unix/Android Bionic host")
	}

	prefix := t.TempDir()
	if err := os.WriteFile(filepath.Join(prefix, ".update-timestamp"), []byte("1"), 0o644); err != nil {
		t.Fatalf("write .update-timestamp: %v", err)
	}
	if err := os.WriteFile(filepath.Join(prefix, "system.reg"), []byte("WINE REGISTRY"), 0o644); err != nil {
		t.Fatalf("write system.reg: %v", err)
	}
	dosdevices := filepath.Join(prefix, "dosdevices")
	if err := os.MkdirAll(dosdevices, 0o755); err != nil {
		t.Fatalf("mkdir dosdevices: %v", err)
	}
	cLink := filepath.Join(dosdevices, "c:")
	if err := os.WriteFile(cLink, []byte("proot fake"), 0o644); err != nil {
		t.Fatalf("write fake c:: %v", err)
	}

	sup := NewSupervisor(nil, nil, nil, nil)
	inited, err := sup.InitPrefix(context.Background(), SessionConfig{
		WinePrefixDir:  prefix,
		WineRuntimeDir: filepath.Join(t.TempDir(), "wine"),
	}, nil)
	if err != nil {
		t.Fatalf("InitPrefix returned error: %v", err)
	}
	if inited {
		t.Fatalf("expected already-converged prefix to return inited=false")
	}
	target, err := os.Readlink(cLink)
	if err != nil {
		t.Fatalf("expected InitPrefix to repair dosdevices/c: into symlink, err=%v", err)
	}
	if target != "../drive_c" {
		t.Fatalf("expected dosdevices/c: -> ../drive_c, got %q", target)
	}
}
