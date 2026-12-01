// Package contract defines the stable JSON schemas and CLI stdout/stderr stream emitter
// used between AICP and AICL without exporting Go packages for direct import.
package contract

import (
	"encoding/json"
	"fmt"
	"io"
	"time"
)

// CurrentSchemaVersion identifies the stable CLI response & manifest contract version.
const CurrentSchemaVersion = 2

// CatalogCategoryAICP aligns with AICL catalog.json v2 category routing.
const CatalogCategoryAICP = "AICP"

// ResponseEnvelope is the uniform JSON wrapper written to stdout in --json mode.
type ResponseEnvelope struct {
	SchemaVersion int          `json:"schemaVersion"`
	Command       string       `json:"command"`
	Success       bool         `json:"success"`
	Data          any          `json:"data,omitempty"`
	Error         *ErrorDetail `json:"error,omitempty"`
	Timestamp     string       `json:"timestamp"`
}

// ErrorDetail carries structured failure metadata for programmatic clients.
type ErrorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Details string `json:"details,omitempty"`
}

// VersionPayload is the data payload returned by the `version` subcommand.
type VersionPayload struct {
	SchemaVersion int    `json:"schemaVersion"`
	Version       string `json:"version"`
	BuildNumber   string `json:"buildNumber"`
	Commit        string `json:"commit"`
	GoVersion     string `json:"goVersion"`
	OS            string `json:"os"`
	Arch          string `json:"arch"`
}

// ModuleDescriptor represents one capability module status exposed to AICL.
type ModuleDescriptor struct {
	ID             string            `json:"id"`
	Name           string            `json:"name"`
	Description    string            `json:"description"`
	CapabilityType string            `json:"capabilityType"`
	Priority       int               `json:"priority"`
	Enabled        bool              `json:"enabled"`
	Available      bool              `json:"available"`
	Metadata       map[string]string `json:"metadata,omitempty"`
}

// ModulesPayload is the data payload returned by the `modules` subcommand.
type ModulesPayload struct {
	Count   int                `json:"count"`
	Modules []ModuleDescriptor `json:"modules"`
}

// ManifestAction declares a single reversible patch or verification step.
type ManifestAction struct {
	ID              string            `json:"id"`
	Type            string            `json:"type"`
	Target          string            `json:"target"`
	Method          string            `json:"method,omitempty"`
	RequiresBackup  bool              `json:"requiresBackup"`
	SyncSHAManifest bool              `json:"syncShaManifest"`
	Params          map[string]string `json:"params,omitempty"`
}

// RollbackMetadata defines how a patch manifest can be safely reverted.
type RollbackMetadata struct {
	Strategy     string   `json:"strategy"`
	BackupSuffix string   `json:"backupSuffix,omitempty"`
	ResyncSHA    bool     `json:"resyncSha"`
	TargetPaths  []string `json:"targetPaths,omitempty"`
}

// PatchManifest defines the standalone AICP patch package contract aligned with AICL catalog.json v2.
type PatchManifest struct {
	SchemaVersion          int               `json:"schemaVersion"`
	ID                     string            `json:"id"`
	Name                   string            `json:"name"`
	Version                string            `json:"version"`
	Category               string            `json:"category"`
	CompatibleGameVersions []string          `json:"compatibleGameVersions"`
	SHA256                 string            `json:"sha256"`
	Actions                []ManifestAction  `json:"actions"`
	Rollback               RollbackMetadata  `json:"rollback"`
	Metadata               map[string]string `json:"metadata,omitempty"`
}

// ManifestValidationPayload is the data payload returned by `validate-manifest`.
type ManifestValidationPayload struct {
	Valid    bool           `json:"valid"`
	Path     string         `json:"path"`
	Manifest *PatchManifest `json:"manifest,omitempty"`
	Errors   []string       `json:"errors"`
	Warnings []string       `json:"warnings"`
}

// Emitter enforces strict separation between structured stdout data and stderr logs.
type Emitter struct {
	Stdout   io.Writer
	Stderr   io.Writer
	JSONMode bool
	Now      func() time.Time
}

// NewEmitter creates a configured stream emitter using UTC timestamps by default.
func NewEmitter(stdout, stderr io.Writer, jsonMode bool) *Emitter {
	return &Emitter{
		Stdout:   stdout,
		Stderr:   stderr,
		JSONMode: jsonMode,
		Now:      func() time.Time { return time.Now().UTC() },
	}
}

// Logf writes diagnostic messages exclusively to stderr.
func (e *Emitter) Logf(format string, args ...any) error {
	if e == nil || e.Stderr == nil {
		return fmt.Errorf("stderr writer is not configured")
	}
	_, err := fmt.Fprintf(e.Stderr, format+"\n", args...)
	return err
}

// EmitSuccess outputs structured data (JSON envelope in --json mode, or plain lines).
func (e *Emitter) EmitSuccess(command string, data any, humanText string) error {
	if e == nil || e.Stdout == nil {
		return fmt.Errorf("stdout writer is not configured")
	}
	if !e.JSONMode {
		_, err := fmt.Fprintln(e.Stdout, humanText)
		return err
	}
	env := ResponseEnvelope{
		SchemaVersion: CurrentSchemaVersion,
		Command:       command,
		Success:       true,
		Data:          data,
		Timestamp:     e.timestamp(),
	}
	return writeJSONLine(e.Stdout, env)
}

// EmitFailure writes a structured error envelope to stdout in --json mode and logs context to stderr.
func (e *Emitter) EmitFailure(command, code, message, details string, data any) error {
	if e == nil {
		return fmt.Errorf("emitter is nil")
	}
	if e.Stderr != nil {
		if details != "" {
			if _, err := fmt.Fprintf(e.Stderr, "[ERROR] %s (%s): %s - %s\n", command, code, message, details); err != nil {
				return fmt.Errorf("write stderr: %w", err)
			}
		} else {
			if _, err := fmt.Fprintf(e.Stderr, "[ERROR] %s (%s): %s\n", command, code, message); err != nil {
				return fmt.Errorf("write stderr: %w", err)
			}
		}
	}
	if !e.JSONMode {
		return nil
	}
	if e.Stdout == nil {
		return fmt.Errorf("stdout writer is not configured")
	}
	env := ResponseEnvelope{
		SchemaVersion: CurrentSchemaVersion,
		Command:       command,
		Success:       false,
		Data:          data,
		Error: &ErrorDetail{
			Code:    code,
			Message: message,
			Details: details,
		},
		Timestamp: e.timestamp(),
	}
	return writeJSONLine(e.Stdout, env)
}

func (e *Emitter) timestamp() string {
	nowFn := e.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return nowFn().UTC().Format(time.RFC3339)
}

func writeJSONLine(w io.Writer, value any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return fmt.Errorf("encode json output: %w", err)
	}
	return nil
}
