package manifest_test

import (
	"path/filepath"
	"testing"

	"github.com/hazure/aicp/internal/manifest"
)

func TestValidateGoldenManifests(t *testing.T) {
	opts := manifest.DefaultValidationOptions()

	validPath := filepath.Join("..", "..", "testdata", "golden", "manifest", "valid_unmosaic_manifest.json")
	res, err := manifest.ParseAndValidateFile(validPath, opts)
	if err != nil {
		t.Fatalf("ParseAndValidateFile valid failed: %v", err)
	}
	if !res.Valid || len(res.Errors) != 0 {
		t.Fatalf("expected valid manifest, got errors=%v", res.Errors)
	}

	invalidPath := filepath.Join("..", "..", "testdata", "golden", "manifest", "invalid_missing_id.json")
	badRes, err := manifest.ParseAndValidateFile(invalidPath, opts)
	if err != nil {
		t.Fatalf("ParseAndValidateFile invalid JSON read failed: %v", err)
	}
	if badRes.Valid || len(badRes.Errors) == 0 {
		t.Fatalf("expected validation errors on invalid fixture, got valid=%v", badRes.Valid)
	}
}
