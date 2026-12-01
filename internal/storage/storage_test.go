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

func TestMatchManifestEntryExactBasename(t *testing.T) {
	if !storage.MatchManifestEntry(`Managed\Assembly-CSharp.dll`, "AliceInCradle_Data/Managed/Assembly-CSharp.dll") {
		t.Fatalf("expected backslash entry to match Assembly-CSharp.dll")
	}
	if !storage.MatchManifestEntry(`managed/assembly-csharp.dll`, "Assembly-CSharp.dll") {
		t.Fatalf("expected case-insensitive match")
	}
	if storage.MatchManifestEntry(`Managed/Assembly-CSharp-firstpass.dll`, "Assembly-CSharp.dll") {
		t.Fatalf("must not collide Assembly-CSharp-firstpass.dll with Assembly-CSharp.dll")
	}
	if storage.MatchManifestEntry(`../..`, "Assembly-CSharp.dll") {
		t.Fatalf("must reject traversal basenames")
	}
}

func TestResolveGameLayoutAndWineDriveTranslation(t *testing.T) {
	hostRoot := t.TempDir()
	gameRel := filepath.Join("Games", "0.30i-AliceInCradle")
	gameDir := filepath.Join(hostRoot, gameRel)
	managedDir := filepath.Join(gameDir, "aliceincradle_data", "Managed")
	saDir := filepath.Join(gameDir, "aliceincradle_data", "streamingassets")
	if err := os.MkdirAll(managedDir, 0o755); err != nil {
		t.Fatalf("MkdirAll managed: %v", err)
	}
	if err := os.MkdirAll(saDir, 0o755); err != nil {
		t.Fatalf("MkdirAll streamingassets: %v", err)
	}
	shaPath := filepath.Join(saDir, "_SHA.txt")
	if err := os.WriteFile(shaPath, []byte("Managed/unsafeAssem.dll\nabc\n"), 0o644); err != nil {
		t.Fatalf("WriteFile _SHA.txt: %v", err)
	}
	stubPath := filepath.Join(gameDir, "stub.exe")
	if err := os.WriteFile(stubPath, []byte("MZ"), 0o644); err != nil {
		t.Fatalf("WriteFile stub.exe: %v", err)
	}

	resolver := storage.NewPathResolver(storage.ResolverConfig{
		GamesRoot:       filepath.Join(hostRoot, "Games"),
		WineDrivePrefix: "Z:",
		WineHostRoot:    hostRoot,
	})

	wineInput := `z:\Games\0.30i-AliceInCradle\`
	layout, err := resolver.ResolveGameLayout(wineInput, "stub.exe")
	if err != nil {
		t.Fatalf("ResolveGameLayout failed: %v", err)
	}
	if layout.GameRoot != gameDir {
		t.Fatalf("expected GameRoot %q, got %q", gameDir, layout.GameRoot)
	}
	if !layout.HasSHAManifest || layout.SHAManifestPath != shaPath {
		t.Fatalf("expected SHAManifestPath %q, got %q (has=%v)", shaPath, layout.SHAManifestPath, layout.HasSHAManifest)
	}
	if !layout.HasStub || layout.StubPath != stubPath {
		t.Fatalf("expected StubPath %q, got %q (has=%v)", stubPath, layout.StubPath, layout.HasStub)
	}

	target, exists, err := resolver.ResolveTargetPath(wineInput, `AliceInCradle_Data\Managed/new_file.txt`)
	if err != nil || exists {
		t.Fatalf("ResolveTargetPath failed (exists=%v): %v", exists, err)
	}
	expectedNew := filepath.Join(managedDir, "new_file.txt")
	if target != expectedNew {
		t.Fatalf("expected %q, got %q", expectedNew, target)
	}

	// Unconfigured Wine drive mapping must fail explicitly on POSIX rather than creating a fake Z:\ directory.
	unmapped := storage.NewPathResolver(storage.ResolverConfig{})
	if _, err := unmapped.ResolveHostPath(`C:\Games\AliceInCradle`); err == nil {
		t.Fatalf("expected error for unmapped Windows drive path on POSIX")
	}

	if _, err := storage.JoinCrossPlatform(`\\server\share`, "..", "evil"); err == nil {
		t.Fatalf("expected error when traversing above UNC share")
	}
}

func TestAtomicPatchRegionsAndCircuitBreaker(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "sample.dll")
	backup := target + ".orig"
	orig := []byte("HEADER_AAAA_MIDDLE_BBBB_TAIL")
	if err := os.WriteFile(target, orig, 0o644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	// Circuit breaker mismatch must fail before creating backup or mutating file.
	_, err := storage.PatchRegionsAtomic(target, []storage.PatchRegion{
		{Offset: 7, Expected: []byte("XXXX"), Replacement: []byte("YYYY")},
	}, backup)
	if err == nil {
		t.Fatalf("expected circuit breaker error")
	}
	if _, statErr := os.Stat(backup); !os.IsNotExist(statErr) {
		t.Fatalf("expected no backup file created on pre-write failure")
	}

	// Valid multi-region replacement.
	outcome, err := storage.PatchRegionsAtomic(target, []storage.PatchRegion{
		{Offset: 19, Expected: []byte("BBBB"), Replacement: []byte("2222")},
		{Offset: 7, Expected: []byte("AAAA"), Replacement: []byte("1111")},
	}, backup)
	if err != nil {
		t.Fatalf("PatchRegionsAtomic failed: %v", err)
	}
	if !outcome.CreatedBackup || outcome.FileSize != int64(len(orig)) {
		t.Fatalf("unexpected outcome: %+v", outcome)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("ReadFile patched failed: %v", err)
	}
	if string(got) != "HEADER_1111_MIDDLE_2222_TAIL" {
		t.Fatalf("unexpected patched content: %q", string(got))
	}
	bakBytes, err := os.ReadFile(backup)
	if err != nil || string(bakBytes) != string(orig) {
		t.Fatalf("backup mismatch: err=%v content=%q", err, string(bakBytes))
	}
}
