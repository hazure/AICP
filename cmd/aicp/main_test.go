package main

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hazure/aicp/internal/contract"
)

func decodeEnvelope(t *testing.T, stdoutBytes []byte) contract.ResponseEnvelope {
	t.Helper()
	var env contract.ResponseEnvelope
	dec := json.NewDecoder(bytes.NewReader(stdoutBytes))
	if err := dec.Decode(&env); err != nil {
		t.Fatalf("stdout must be pure valid JSON, got %q: %v", string(stdoutBytes), err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err == nil {
		t.Fatalf("stdout contains trailing non-single-JSON content after envelope: %q", string(stdoutBytes))
	}
	return env
}

func TestCLIVersionJSON(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := Run(context.Background(), []string{"version", "--json"}, &stdout, &stderr, func(string) (string, bool) { return "", false })
	if code != 0 {
		t.Fatalf("expected exit 0, got %d (stderr=%s)", code, stderr.String())
	}
	env := decodeEnvelope(t, stdout.Bytes())
	if !env.Success || env.Command != "version" {
		t.Fatalf("unexpected envelope: %+v", env)
	}
}

func TestCLIModulesJSONAndDynamicDisable(t *testing.T) {
	var stdout, stderr bytes.Buffer
	envMap := map[string]string{
		"AICP_DISABLED_MODULES": "patcher.stub",
	}
	code := Run(context.Background(), []string{"modules", "--json"}, &stdout, &stderr, func(k string) (string, bool) {
		v, ok := envMap[k]
		return v, ok
	})
	if code != 0 {
		t.Fatalf("expected exit 0, got %d (stderr=%s)", code, stderr.String())
	}

	env := decodeEnvelope(t, stdout.Bytes())
	if !env.Success || env.Command != "modules" {
		t.Fatalf("unexpected envelope: %+v", env)
	}

	rawData, err := json.Marshal(env.Data)
	if err != nil {
		t.Fatalf("marshal data failed: %v", err)
	}
	var payload contract.ModulesPayload
	if err := json.Unmarshal(rawData, &payload); err != nil {
		t.Fatalf("unmarshal modules payload failed: %v", err)
	}
	if payload.Count < 4 {
		t.Fatalf("expected >=4 built-in modules, got %d", payload.Count)
	}

	foundDisabled := false
	for _, m := range payload.Modules {
		if m.ID == "patcher.stub" {
			foundDisabled = !m.Enabled
		}
	}
	if !foundDisabled {
		t.Fatalf("expected patcher.stub to be marked disabled dynamically: %+v", payload.Modules)
	}
}

func TestCLIValidateManifestJSONBothFlagPositions(t *testing.T) {
	validManifest := filepath.Join("..", "..", "testdata", "golden", "manifest", "valid_unmosaic_manifest.json")

	for _, args := range [][]string{
		{"validate-manifest", validManifest, "--json"},
		{"validate-manifest", "--json", validManifest},
	} {
		var stdout, stderr bytes.Buffer
		code := Run(context.Background(), args, &stdout, &stderr, func(string) (string, bool) { return "", false })
		if code != 0 {
			t.Fatalf("args=%v expected exit 0, got %d (stdout=%s stderr=%s)", args, code, stdout.String(), stderr.String())
		}
		env := decodeEnvelope(t, stdout.Bytes())
		if !env.Success {
			t.Fatalf("args=%v expected success=true, got %+v", args, env)
		}
		if !strings.Contains(stderr.String(), "[INFO]") {
			t.Fatalf("expected diagnostic log exclusively on stderr, got %q", stderr.String())
		}
	}

	invalidManifest := filepath.Join("..", "..", "testdata", "golden", "manifest", "invalid_missing_id.json")
	var stdout, stderr bytes.Buffer
	code := Run(context.Background(), []string{"validate-manifest", invalidManifest, "--json"}, &stdout, &stderr, func(string) (string, bool) { return "", false })
	if code == 0 {
		t.Fatalf("expected non-zero exit code for invalid manifest")
	}
	env := decodeEnvelope(t, stdout.Bytes())
	if env.Success || env.Error == nil || env.Error.Code != "MANIFEST_VALIDATION_FAILED" {
		t.Fatalf("unexpected failure envelope: %+v", env)
	}
	if !strings.Contains(stderr.String(), "[ERROR]") {
		t.Fatalf("expected error log on stderr, got %q", stderr.String())
	}
}
