package contract_test

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/hazure/aicp/internal/contract"
)

func TestEmitterStrictStdoutStderrSeparation(t *testing.T) {
	var stdout, stderr bytes.Buffer
	em := contract.NewEmitter(&stdout, &stderr, true)
	em.Now = func() time.Time { return time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC) }

	if err := em.Logf("diagnostic line %d", 1); err != nil {
		t.Fatalf("Logf failed: %v", err)
	}
	payload := contract.VersionPayload{
		SchemaVersion: contract.CurrentSchemaVersion,
		Version:       "v0.1.0a",
		BuildNumber:   "1",
		Commit:        "abc123",
		GoVersion:     "go1.22",
		OS:            "windows",
		Arch:          "amd64",
	}
	if err := em.EmitSuccess("version", payload, "v0.1.0a"); err != nil {
		t.Fatalf("EmitSuccess failed: %v", err)
	}

	var env contract.ResponseEnvelope
	if err := json.Unmarshal(stdout.Bytes(), &env); err != nil {
		t.Fatalf("stdout must be pure valid JSON, got %q: %v", stdout.String(), err)
	}
	if !env.Success || env.Command != "version" || env.SchemaVersion != contract.CurrentSchemaVersion {
		t.Fatalf("unexpected envelope: %+v", env)
	}
	if stderr.String() != "diagnostic line 1\n" {
		t.Fatalf("unexpected stderr output: %q", stderr.String())
	}
}

func TestEmitterFailureWritesJSONToStdoutAndLogsToStderr(t *testing.T) {
	var stdout, stderr bytes.Buffer
	em := contract.NewEmitter(&stdout, &stderr, true)
	em.Now = func() time.Time { return time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC) }

	if err := em.EmitFailure("validate-manifest", "INVALID_MANIFEST", "validation failed", "missing id", nil); err != nil {
		t.Fatalf("EmitFailure failed: %v", err)
	}

	var env contract.ResponseEnvelope
	if err := json.Unmarshal(stdout.Bytes(), &env); err != nil {
		t.Fatalf("stdout must be valid JSON on error, got %q: %v", stdout.String(), err)
	}
	if env.Success || env.Error == nil || env.Error.Code != "INVALID_MANIFEST" {
		t.Fatalf("unexpected failure envelope: %+v", env)
	}
	if stderr.Len() == 0 {
		t.Fatalf("expected error diagnostic written to stderr")
	}
}
