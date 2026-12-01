package compat_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/hazure/aicp/internal/compat"
)

func TestMatchGameVersion(t *testing.T) {
	rules := []string{"0.30i", "0.31*", ">=1.04"}

	cases := []struct {
		ver  string
		want bool
	}{
		{"ver0.30i", true},
		{"030i", true},
		{"0.31a", true},
		{"1.05", true},
		{"0.29", false},
	}

	for _, tc := range cases {
		got, err := compat.MatchGameVersion(tc.ver, rules)
		if err != nil {
			t.Fatalf("MatchGameVersion(%q) error: %v", tc.ver, err)
		}
		if got != tc.want {
			t.Fatalf("MatchGameVersion(%q) = %v, want %v", tc.ver, got, tc.want)
		}
	}
}

func TestSHA256Verifier(t *testing.T) {
	ctx := context.Background()
	tmp := filepath.Join(t.TempDir(), "sample.bin")
	payload := []byte("alice-in-cradle-patch-baseline")
	if err := os.WriteFile(tmp, payload, 0o644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
	sum := sha256.Sum256(payload)
	expected := hex.EncodeToString(sum[:])

	v := compat.SHA256Verifier{}
	if err := v.VerifyFile(ctx, tmp, expected); err != nil {
		t.Fatalf("VerifyFile expected pass, got: %v", err)
	}
	if err := v.VerifyFile(ctx, tmp, "0000"); err == nil {
		t.Fatalf("VerifyFile expected mismatch error")
	}
}
