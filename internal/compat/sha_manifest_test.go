package compat_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hazure/aicp/internal/compat"
)

func TestSyncTargetSHABothFormatsAndExactBasename(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	shaFile := filepath.Join(dir, "_sha.txt")

	origContent := "Managed/Assembly-CSharp-firstpass.dll\r\n" +
		"0000000000000000000000000000000000000000000000000000000000000001\r\n" +
		"Managed/Assembly-CSharp.dll\r\n" +
		"0000000000000000000000000000000000000000000000000000000000000002\r\n" +
		"My Mod/test.bin\n" +
		"0000000000000000000000000000000000000000000000000000000000000004\n" +
		"0000000000000000000000000000000000000000000000000000000000000003  Managed/unsafeAssem.dll\n"

	if err := os.WriteFile(shaFile, []byte(origContent), 0o644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	newAssemblyHash := strings.Repeat("a", 64)
	res, err := compat.SyncTargetSHA(ctx, shaFile, "Assembly-CSharp.dll", newAssemblyHash, true)
	if err != nil {
		t.Fatalf("SyncTargetSHA Assembly-CSharp failed: %v", err)
	}
	if !res.Updated || len(res.UpdatedEntries) != 1 || res.BackupPath == "" {
		t.Fatalf("unexpected sync result: %+v", res)
	}

	newUnsafeHash := strings.Repeat("b", 64)
	res2, err := compat.SyncTargetSHA(ctx, shaFile, "unsafeAssem.dll", newUnsafeHash, false)
	if err != nil {
		t.Fatalf("SyncTargetSHA unsafeAssem failed: %v", err)
	}
	if !res2.Updated || len(res2.UpdatedEntries) != 1 {
		t.Fatalf("unexpected sync2 result: %+v", res2)
	}

	updatedBytes, err := os.ReadFile(shaFile)
	if err != nil {
		t.Fatalf("ReadFile failed: %v", err)
	}
	updatedStr := string(updatedBytes)
	if !strings.Contains(updatedStr, "Managed/Assembly-CSharp-firstpass.dll\r\n0000000000000000000000000000000000000000000000000000000000000001\r\n") {
		t.Fatalf("firstpass entry must remain untouched:\n%s", updatedStr)
	}
	if !strings.Contains(updatedStr, "Managed/Assembly-CSharp.dll\r\n"+newAssemblyHash+"\r\n") {
		t.Fatalf("Assembly-CSharp.dll entry not updated with CRLF preserved:\n%s", updatedStr)
	}
	if !strings.Contains(updatedStr, newUnsafeHash+"  Managed/unsafeAssem.dll\n") {
		t.Fatalf("unsafeAssem.dll single-line entry not updated:\n%s", updatedStr)
	}

	prevBytes, err := os.ReadFile(shaFile + ".prev")
	if err != nil || string(prevBytes) != origContent {
		t.Fatalf(".prev backup mismatch: err=%v", err)
	}
}

func TestRefreshAllSHACaseFallbackAndTraversalDefense(t *testing.T) {
	ctx := context.Background()
	dataDir := filepath.Join(t.TempDir(), "AliceInCradle_Data")
	managed := filepath.Join(dataDir, "managed")
	saDir := filepath.Join(dataDir, "StreamingAssets")
	if err := os.MkdirAll(managed, 0o755); err != nil {
		t.Fatalf("MkdirAll managed: %v", err)
	}
	if err := os.MkdirAll(saDir, 0o755); err != nil {
		t.Fatalf("MkdirAll saDir: %v", err)
	}

	dllPath := filepath.Join(managed, "Assembly-CSharp.dll")
	if err := os.WriteFile(dllPath, []byte("hello-assembly"), 0o644); err != nil {
		t.Fatalf("WriteFile dll: %v", err)
	}
	expectedHash, err := (compat.SHA256Verifier{}).ComputeFile(ctx, dllPath)
	if err != nil {
		t.Fatalf("ComputeFile: %v", err)
	}

	shaFile := filepath.Join(saDir, "_sha.txt")
	if err := os.WriteFile(shaFile, []byte("Managed\\Assembly-CSharp.dll\nstale\nManaged/Missing.dll\nkeep\n"), 0o644); err != nil {
		t.Fatalf("WriteFile _sha.txt: %v", err)
	}

	res, err := compat.RefreshAllSHA(ctx, dataDir, shaFile, true)
	if err != nil {
		t.Fatalf("RefreshAllSHA failed: %v", err)
	}
	if !res.Updated || len(res.UpdatedEntries) != 1 || len(res.SkippedMissing) != 1 {
		t.Fatalf("unexpected RefreshAllSHA result: %+v", res)
	}
	got, err := os.ReadFile(shaFile)
	if err != nil {
		t.Fatalf("ReadFile _sha.txt: %v", err)
	}
	if !strings.Contains(string(got), "Managed\\Assembly-CSharp.dll\n"+expectedHash+"\n") {
		t.Fatalf("expected updated hash in _sha.txt, got:\n%s", string(got))
	}

	// Traversal entry inside _sha.txt must be blocked.
	evilSHA := filepath.Join(saDir, "_evil_sha.txt")
	if err := os.WriteFile(evilSHA, []byte("../../etc/passwd\nstale\n"), 0o644); err != nil {
		t.Fatalf("WriteFile evil: %v", err)
	}
	if _, err := compat.RefreshAllSHA(ctx, dataDir, evilSHA, false); err == nil {
		t.Fatalf("expected traversal path in _sha.txt to be blocked")
	}
}
