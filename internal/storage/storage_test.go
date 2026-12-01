package storage_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/hazure/aicp/internal/storage"
)

func TestCrossPlatformAndWinePaths(t *testing.T) {
	if got := storage.DetectPathStyle(`Z:\data\data\com.termux\files\home\aicp`); got != storage.StyleWindows {
		t.Fatalf("expected StyleWindows, got %s", got)
	}
	if got := storage.DetectPathStyle(`\\host\share\Games`); got != storage.StyleWindowsUNC {
		t.Fatalf("expected StyleWindowsUNC, got %s", got)
	}
	if got := storage.DetectPathStyle(`/data/data/com.termux/files/home`); got != storage.StylePOSIX {
		t.Fatalf("expected StylePOSIX, got %s", got)
	}

	joinedWin, err := storage.JoinCrossPlatform(`Z:\games\`, "0.30i-AliceInCradle", "AliceInCradle_Data/Managed/unsafeAssem.dll")
	if err != nil {
		t.Fatalf("JoinCrossPlatform failed: %v", err)
	}
	if joinedWin != `Z:\games\0.30i-AliceInCradle\AliceInCradle_Data\Managed\unsafeAssem.dll` {
		t.Fatalf("unexpected Windows joined path: %q", joinedWin)
	}

	resolver := storage.NewPathResolver(storage.ResolverConfig{
		GamesRoot:       `C:\AICL\Games`,
		ModsRoot:        `C:\AICL\Mods`,
		WineDrivePrefix: "z:",
		WineHostRoot:    "/data/data/com.termux/files/home",
	})

	gameDir, err := resolver.GameDir("ver0.30i")
	if err != nil {
		t.Fatalf("GameDir failed: %v", err)
	}
	if gameDir != `C:\AICL\Games\ver0.30i-AliceInCradle` {
		t.Fatalf("unexpected GameDir: %q", gameDir)
	}

	hostPath, ok, err := resolver.TranslateWineToHost(`Z:\aicp\AliceInCradle_Data\StreamingAssets\_sha.txt`)
	if err != nil || !ok {
		t.Fatalf("TranslateWineToHost failed (ok=%v): %v", ok, err)
	}
	if hostPath != "/data/data/com.termux/files/home/aicp/AliceInCradle_Data/StreamingAssets/_sha.txt" {
		t.Fatalf("unexpected mapped host path: %q", hostPath)
	}

	winePath, ok, err := resolver.TranslateHostToWine("/data/data/com.termux/files/home/aicp/stub.exe")
	if err != nil || !ok {
		t.Fatalf("TranslateHostToWine failed (ok=%v): %v", ok, err)
	}
	if winePath != `Z:\aicp\stub.exe` {
		t.Fatalf("unexpected mapped wine path: %q", winePath)
	}
}

func TestValidateRelativePathBlocksTraversal(t *testing.T) {
	badPaths := []string{
		"",
		"../secret.txt",
		`..\secret.txt`,
		`/etc/passwd`,
		`C:\Windows\System32\cmd.exe`,
		`\\server\share\file`,
		"a\x00b",
	}
	for _, p := range badPaths {
		if _, err := storage.ValidateRelativePath(p); err == nil {
			t.Fatalf("expected error for unsafe path %q", p)
		}
	}

	good, err := storage.ValidateRelativePath(`AliceInCradle_Data\Managed/Assembly-CSharp.dll`)
	if err != nil || good != "AliceInCradle_Data/Managed/Assembly-CSharp.dll" {
		t.Fatalf("unexpected validated path %q (err=%v)", good, err)
	}
}

func TestResolveExistingRelativeCaseFallback(t *testing.T) {
	root := t.TempDir()
	managed := filepath.Join(root, "AliceInCradle_Data", "Managed")
	if err := os.MkdirAll(managed, 0o755); err != nil {
		t.Fatalf("MkdirAll failed: %v", err)
	}
	dllPath := filepath.Join(managed, "Assembly-CSharp.dll")
	if err := os.WriteFile(dllPath, []byte("MZ"), 0o644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	resolved, err := storage.ResolveExistingRelative(root, "aliceincradle_data/managed/assembly-csharp.dll")
	if err != nil {
		t.Fatalf("ResolveExistingRelative failed: %v", err)
	}
	if resolved != dllPath {
		t.Fatalf("expected %q, got %q", dllPath, resolved)
	}
}
