package storage_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/hazure/aicp/internal/storage"
)

func TestSandboxBlocksTraversalSymlinkAndProtectedPaths(t *testing.T) {
	hostRoot := t.TempDir()
	gameRoot := filepath.Join(hostRoot, "Games", "0.30i-AliceInCradle")
	managed := filepath.Join(gameRoot, "AliceInCradle_Data", "Managed")
	if err := os.MkdirAll(managed, 0o755); err != nil {
		t.Fatalf("MkdirAll managed: %v", err)
	}
	safeDLL := filepath.Join(managed, "Assembly-CSharp.dll")
	if err := os.WriteFile(safeDLL, []byte("MZ"), 0o644); err != nil {
		t.Fatalf("WriteFile safeDLL: %v", err)
	}

	outsideDir := filepath.Join(hostRoot, "outside")
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatalf("MkdirAll outside: %v", err)
	}
	outsideSecret := filepath.Join(outsideDir, "secret.dll")
	if err := os.WriteFile(outsideSecret, []byte("SECRET"), 0o644); err != nil {
		t.Fatalf("WriteFile outsideSecret: %v", err)
	}

	// Symlink inside Managed pointing outside gameRoot.
	escapeLink := filepath.Join(managed, "escape.dll")
	if err := os.Symlink(outsideSecret, escapeLink); err != nil {
		t.Fatalf("Symlink escape: %v", err)
	}

	// Symlink pointing to another file strictly within gameRoot.
	internalLink := filepath.Join(managed, "alias.dll")
	if err := os.Symlink(safeDLL, internalLink); err != nil {
		t.Fatalf("Symlink internal: %v", err)
	}

	resolver := storage.NewPathResolver(storage.ResolverConfig{
		WineDrivePrefix: "Z:",
		WineHostRoot:    hostRoot,
	})
	sb := storage.NewSandbox(resolver, storage.DefaultSandboxPolicy())

	// 1. Valid path through Wine Z:\ mapping succeeds.
	got, safeRel, err := sb.ValidateTargetPath(`Z:\Games\0.30i-AliceInCradle`, `AliceInCradle_Data\Managed/Assembly-CSharp.dll`)
	if err != nil {
		t.Fatalf("expected valid path to pass sandbox: %v", err)
	}
	if safeRel != "AliceInCradle_Data/Managed/Assembly-CSharp.dll" || got != safeDLL {
		t.Fatalf("unexpected sandbox resolution: got=%q rel=%q", got, safeRel)
	}

	// 2. Traversal / mixed separators / drive injection blocked.
	traversalCases := []string{
		"../outside/secret.dll",
		`..\outside\secret.dll`,
		`AliceInCradle_Data/Managed/../../../outside/secret.dll`,
		`C:\Windows\System32\cmd.exe`,
		`/etc/passwd`,
		`\\server\share\dll`,
		"bad\x00.dll",
	}
	for _, tc := range traversalCases {
		if _, _, err := sb.ValidateTargetPath(gameRoot, tc); !errors.Is(err, storage.ErrSandboxTraversal) {
			t.Fatalf("case %q: expected ErrSandboxTraversal, got %v", tc, err)
		}
	}

	// 3. Symlink escape outside authorized game root blocked.
	if _, _, err := sb.ValidateTargetPath(gameRoot, "AliceInCradle_Data/Managed/escape.dll"); !errors.Is(err, storage.ErrSandboxSymlinkEscape) {
		t.Fatalf("expected ErrSandboxSymlinkEscape for escaping symlink, got %v", err)
	}

	// 4. Symlink inside root allowed when AllowSymlinksWithinRoot=true, blocked when false.
	if _, _, err := sb.ValidateTargetPath(gameRoot, "AliceInCradle_Data/Managed/alias.dll"); err != nil {
		t.Fatalf("expected internal symlink to succeed when AllowSymlinksWithinRoot=true, got %v", err)
	}
	strictPolicy := storage.DefaultSandboxPolicy()
	strictPolicy.AllowSymlinksWithinRoot = false
	strictSB := storage.NewSandbox(resolver, strictPolicy)
	if _, _, err := strictSB.ValidateTargetPath(gameRoot, "AliceInCradle_Data/Managed/alias.dll"); !errors.Is(err, storage.ErrSandboxSymlinkEscape) {
		t.Fatalf("expected strict sandbox to block internal symlink, got %v", err)
	}

	// 5. Protected system paths blocked even if inside relative path.
	protectedCases := []string{
		"Windows/System32/kernel32.dll",
		"System32/evil.dll",
		"etc/hosts",
		"system/framework/core.jar",
		".aicp/rollback/meta.json",
		"nested/Windows/System32/bad.dll",
		"AliceInCradle_Data/.git/evil.dll",
		"AliceInCradle_Data/BepInEx/evil.dll",
	}
	for _, tc := range protectedCases {
		if _, _, err := sb.ValidateTargetPath(gameRoot, tc); !errors.Is(err, storage.ErrSandboxProtectedPath) {
			t.Fatalf("case %q: expected ErrSandboxProtectedPath, got %v", tc, err)
		}
	}

	// 6. Non-existent target under valid directory checks parent symlink safety too.
	dirEscape := filepath.Join(managed, "linked_dir")
	if err := os.Symlink(outsideDir, dirEscape); err != nil {
		t.Fatalf("Symlink dirEscape: %v", err)
	}
	if _, _, err := sb.ValidateTargetPath(gameRoot, "AliceInCradle_Data/Managed/linked_dir/new.dll"); !errors.Is(err, storage.ErrSandboxSymlinkEscape) {
		t.Fatalf("expected symlinked directory escape for non-existent child to be blocked, got %v", err)
	}
}
