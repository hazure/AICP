// Package manifest parses and validates standalone AICP patch manifests aligned
// with AICL catalog.json v2 semantics.
package manifest

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/hazure/aicp/internal/contract"
	"github.com/hazure/aicp/internal/storage"
)

// ValidationOptions controls schema and policy rules without hardcoding fixed constraints.
type ValidationOptions struct {
	AllowedSchemaVersions []int
	AllowedCategories     []string
	RequireSHA256         bool
	RequireActions        bool
}

// DefaultValidationOptions returns the standard AICL v2 alignment policy.
func DefaultValidationOptions() ValidationOptions {
	return ValidationOptions{
		AllowedSchemaVersions: []int{contract.CurrentSchemaVersion},
		AllowedCategories:     []string{contract.CatalogCategoryAICP},
		RequireSHA256:         true,
		RequireActions:        true,
	}
}

// ParseAndValidateFile reads a manifest JSON file from disk and validates it.
func ParseAndValidateFile(path string, opts ValidationOptions) (res contract.ManifestValidationPayload, err error) {
	trimmedPath := strings.TrimSpace(path)
	if trimmedPath == "" {
		return contract.ManifestValidationPayload{
			Valid:    false,
			Path:     path,
			Errors:   []string{"manifest path is empty"},
			Warnings: []string{},
		}, fmt.Errorf("manifest path is empty")
	}

	f, err := os.Open(trimmedPath)
	if err != nil {
		return contract.ManifestValidationPayload{
			Valid:    false,
			Path:     trimmedPath,
			Errors:   []string{fmt.Sprintf("open manifest: %v", err)},
			Warnings: []string{},
		}, fmt.Errorf("open manifest %q: %w", trimmedPath, err)
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("close manifest %q: %w", trimmedPath, closeErr)
		}
	}()

	return ParseAndValidateReader(f, trimmedPath, opts)
}

// ParseAndValidateReader decodes a manifest JSON stream and applies validation rules.
func ParseAndValidateReader(r io.Reader, sourcePath string, opts ValidationOptions) (contract.ManifestValidationPayload, error) {
	res := contract.ManifestValidationPayload{
		Valid:    false,
		Path:     sourcePath,
		Errors:   []string{},
		Warnings: []string{},
	}

	data, err := io.ReadAll(io.LimitReader(r, 4<<20))
	if err != nil {
		res.Errors = append(res.Errors, fmt.Sprintf("read manifest: %v", err))
		return res, fmt.Errorf("read manifest %q: %w", sourcePath, err)
	}

	var m contract.PatchManifest
	if err := json.Unmarshal(data, &m); err != nil {
		res.Errors = append(res.Errors, fmt.Sprintf("invalid json: %v", err))
		return res, fmt.Errorf("decode manifest %q: %w", sourcePath, err)
	}

	errs, warns := ValidateManifest(&m, opts)
	res.Manifest = &m
	res.Errors = errs
	res.Warnings = warns
	res.Valid = len(errs) == 0
	return res, nil
}

// ValidateManifest checks required fields, SHA-256 syntax, action target safety, and rollback metadata.
func ValidateManifest(m *contract.PatchManifest, opts ValidationOptions) (errs []string, warns []string) {
	errs = []string{}
	warns = []string{}
	if m == nil {
		return []string{"manifest is nil"}, warns
	}

	if len(opts.AllowedSchemaVersions) > 0 && !containsInt(opts.AllowedSchemaVersions, m.SchemaVersion) {
		errs = append(errs, fmt.Sprintf("unsupported schemaVersion %d", m.SchemaVersion))
	}

	cleanID := strings.TrimSpace(m.ID)
	if cleanID == "" {
		errs = append(errs, "id is required")
	} else if storage.SanitizeSegment(cleanID, "") != cleanID {
		errs = append(errs, fmt.Sprintf("id %q contains unsafe path characters", m.ID))
	}

	if strings.TrimSpace(m.Name) == "" {
		errs = append(errs, "name is required")
	}
	if strings.TrimSpace(m.Version) == "" {
		errs = append(errs, "version is required")
	}

	cat := strings.TrimSpace(m.Category)
	if cat == "" {
		errs = append(errs, "category is required")
	} else if len(opts.AllowedCategories) > 0 && !containsFold(opts.AllowedCategories, cat) {
		errs = append(errs, fmt.Sprintf("category %q is not in allowed categories", m.Category))
	}

	if len(m.CompatibleGameVersions) == 0 {
		errs = append(errs, "compatibleGameVersions must contain at least one entry")
	} else {
		for idx, gv := range m.CompatibleGameVersions {
			if strings.TrimSpace(gv) == "" {
				errs = append(errs, fmt.Sprintf("compatibleGameVersions[%d] must not be empty", idx))
			}
		}
	}

	sha := strings.TrimSpace(m.SHA256)
	if sha == "" {
		if opts.RequireSHA256 {
			errs = append(errs, "sha256 is required")
		} else {
			warns = append(warns, "sha256 is empty; integrity check disabled")
		}
	} else if !isValidSHA256Hex(sha) {
		errs = append(errs, "sha256 must be a 64-character hex digest")
	}

	if opts.RequireActions && len(m.Actions) == 0 {
		errs = append(errs, "actions must contain at least one patch action")
	}
	for i, act := range m.Actions {
		if strings.TrimSpace(act.ID) == "" {
			errs = append(errs, fmt.Sprintf("actions[%d].id is required", i))
		}
		if strings.TrimSpace(act.Type) == "" {
			errs = append(errs, fmt.Sprintf("actions[%d].type is required", i))
		}
		if _, err := storage.ValidateRelativePath(act.Target); err != nil {
			errs = append(errs, fmt.Sprintf("actions[%d].target invalid: %v", i, err))
		}
	}
	if len(m.Actions) > 0 {
		if _, err := ResolveExecutionOrder(m.Actions); err != nil {
			errs = append(errs, err.Error())
		}
	}

	if strings.TrimSpace(m.Rollback.Strategy) == "" {
		errs = append(errs, "rollback.strategy is required")
	}

	return errs, warns
}

func isValidSHA256Hex(raw string) bool {
	if len(raw) != 64 {
		return false
	}
	_, err := hex.DecodeString(raw)
	return err == nil
}

func containsInt(list []int, target int) bool {
	for _, v := range list {
		if v == target {
			return true
		}
	}
	return false
}

func containsFold(list []string, target string) bool {
	for _, v := range list {
		if strings.EqualFold(strings.TrimSpace(v), target) {
			return true
		}
	}
	return false
}
