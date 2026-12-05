// Package runtime implements the Bionic Wine + Native DAC orchestration engine
// and Android :game fullscreen/touch IPC contracts for aicr.
package runtime

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

// ContractSchemaVersion identifies the aicr NDJSON & DAC IPC schema version.
const ContractSchemaVersion = 1

// Environment variable keys exported to Bionic Wine / DAC guest processes.
const (
	EnvDACSessionID      = "AICL_DAC_SESSION_ID"
	EnvDACSocket         = "AICL_DAC_SOCKET"
	EnvDACInputSocket    = "AICL_DAC_INPUT_SOCKET"
	EnvDACFullscreen     = "AICL_DAC_FULLSCREEN"
	EnvDACEnable         = "AICL_DAC_ENABLE"
	EnvDACWidth          = "AICL_DAC_WIDTH"
	EnvDACHeight         = "AICL_DAC_HEIGHT"
	EnvVKInstanceLayers  = "VK_INSTANCE_LAYERS"
	EnvVKLayerPath       = "VK_LAYER_PATH"
	EnvComponentManifest = "AICR_COMPONENT_MANIFEST"
	EnvAudioDriver       = "AICL_AUDIO_DRIVER"
	DefaultDACLayerName  = "VK_LAYER_AICL_DAC"
	DisplayBackendAHBDAC = "ahb-dac"
	AudioDriverDisabled  = "disabled"
	AudioDriverALSA      = "alsa"
	AudioDriverPulse     = "pulse"
	AudioDriverAuto      = "auto"
)

// Supported touch, pointer, and keyboard input event types over DACInputSocket.
const (
	InputEventTouchDown   = "touch_down"
	InputEventTouchMove   = "touch_move"
	InputEventTouchUp     = "touch_up"
	InputEventTouchCancel = "touch_cancel"
	InputEventPointerMove = "pointer_move"
	InputEventKeyDown     = "key_down"
	InputEventKeyUp       = "key_up"
)

// Supported display control plane message types over DACDisplaySocket.
const (
	DisplayMsgHello             = "hello"
	DisplayMsgSurfaceReady      = "surface_ready"
	DisplayMsgSurfaceResize     = "surface_resize"
	DisplayMsgSurfaceDestroyed  = "surface_destroyed"
	DisplayMsgFramePresent      = "frame_present"
	DisplayMsgFramePresented    = "frame_presented"
	DisplayMsgShmFrame          = "shm_frame"
	DisplayMsgConsumerSubscribe = "consumer_subscribe"
	DisplayMsgPing              = "ping"
	DisplayMsgAck               = "ack"
	DisplayMsgError             = "error"
)

// SessionConfig defines soft-coded runtime paths and DAC IPC endpoints for a session.
type SessionConfig struct {
	SessionID             string            `json:"sessionId"`
	DisplayBackend        string            `json:"displayBackend,omitempty"`
	DACLayerDir           string            `json:"dacLayerDir,omitempty"`
	Width                 int               `json:"width,omitempty"`
	Height                int               `json:"height,omitempty"`
	DisplaySocketPath     string            `json:"displaySocketPath,omitempty"`
	InputSocketPath       string            `json:"inputSocketPath,omitempty"`
	Fullscreen            bool              `json:"fullscreen"`
	WineRuntimeDir        string            `json:"wineRuntimeDir"`
	WinePrefixDir         string            `json:"winePrefixDir"`
	GameRootDir           string            `json:"gameRootDir,omitempty"`
	ExecutablePath        string            `json:"executablePath,omitempty"`
	GameArgs              []string          `json:"gameArgs,omitempty"`
	DXVKDir               string            `json:"dxvkDir,omitempty"`
	DXVKDLLs              []string          `json:"dxvkDlls,omitempty"`
	Translator            string            `json:"translator,omitempty"`
	Box64Dir              string            `json:"box64Dir,omitempty"`
	AudioDriver           string            `json:"audioDriver,omitempty"`
	ComponentManifestPath string            `json:"componentManifestPath,omitempty"`
	ComponentHashes       map[string]string `json:"componentHashes,omitempty"`
	PIDFilePath           string            `json:"pidFilePath,omitempty"`
	LogDir                string            `json:"logDir,omitempty"`
	ExtraEnv              map[string]string `json:"extraEnv,omitempty"`
}

// InputEvent represents a single normalized touch, pointer, or key event forwarded from Android :game.
type InputEvent struct {
	Type        string  `json:"type"`
	SessionID   string  `json:"sessionId,omitempty"`
	PointerID   int     `json:"pointerId"`
	NormX       float64 `json:"normX"`
	NormY       float64 `json:"normY"`
	Pressure    float64 `json:"pressure,omitempty"`
	KeyCode     int     `json:"keyCode,omitempty"`
	KeySym      string  `json:"keySym,omitempty"`
	TimestampMs int64   `json:"timestampMs,omitempty"`
}

// Validate enforces supported input event types and normalized [0.0, 1.0] coordinates.
func (e InputEvent) Validate() error {
	switch e.Type {
	case InputEventTouchDown,
		InputEventTouchMove,
		InputEventTouchUp,
		InputEventTouchCancel,
		InputEventPointerMove:
		if e.NormX < 0.0 || e.NormX > 1.0 || e.NormY < 0.0 || e.NormY > 1.0 {
			return fmt.Errorf("normalized coordinates out of [0,1] range: (%.4f, %.4f)", e.NormX, e.NormY)
		}
		if e.PointerID < 0 {
			return fmt.Errorf("pointerId must be >= 0, got %d", e.PointerID)
		}
		return nil
	case InputEventKeyDown, InputEventKeyUp:
		if e.KeyCode <= 0 && e.KeySym == "" {
			return errors.New("key event requires keyCode > 0 or non-empty keySym")
		}
		return nil
	default:
		return fmt.Errorf("unsupported input event type %q", e.Type)
	}
}

// DisplayControlMessage represents a DAC display control packet optionally accompanied by SCM_RIGHTS FDs.
type DisplayControlMessage struct {
	Type      string `json:"type"`
	SessionID string `json:"sessionId,omitempty"`
	Width     int    `json:"width,omitempty"`
	Height    int    `json:"height,omitempty"`
	Format    string `json:"format,omitempty"`
	Stride    int    `json:"stride,omitempty"`
	Offset    int    `json:"offset,omitempty"`
	HasFD     bool   `json:"hasFd,omitempty"`
	Message   string `json:"message,omitempty"`
}

// ErrorInfo carries structured error details in NDJSON events.
type ErrorInfo struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Details string `json:"details,omitempty"`
}

// NDJSONEvent is a single-line JSON record written to stdout in --json mode.
type NDJSONEvent struct {
	SchemaVersion int        `json:"schemaVersion"`
	Command       string     `json:"command"`
	Event         string     `json:"event"`
	Success       bool       `json:"success"`
	Data          any        `json:"data,omitempty"`
	Error         *ErrorInfo `json:"error,omitempty"`
	Timestamp     string     `json:"timestamp"`
}

// NDJSONEmitter enforces strict stdout (pure NDJSON) / stderr (logs) stream separation.
type NDJSONEmitter struct {
	mu       sync.Mutex
	Stdout   io.Writer
	Stderr   io.Writer
	JSONMode bool
}

// NewNDJSONEmitter constructs a thread-safe stream emitter.
func NewNDJSONEmitter(stdout, stderr io.Writer, jsonMode bool) *NDJSONEmitter {
	return &NDJSONEmitter{
		Stdout:   stdout,
		Stderr:   stderr,
		JSONMode: jsonMode,
	}
}

// Logf writes formatted diagnostic logs strictly to stderr.
func (e *NDJSONEmitter) Logf(format string, args ...any) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.Stderr == nil {
		return
	}
	_, _ = fmt.Fprintf(e.Stderr, format+"\n", args...)
}

// EmitEvent writes a single-line NDJSON event to stdout when JSONMode is enabled, or human text otherwise.
func (e *NDJSONEmitter) EmitEvent(command, event string, success bool, data any, errInfo *ErrorInfo, humanLine string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.Stdout == nil {
		return errors.New("stdout writer is nil")
	}
	if !e.JSONMode {
		if humanLine != "" {
			_, err := fmt.Fprintln(e.Stdout, humanLine)
			return err
		}
		return nil
	}
	rec := NDJSONEvent{
		SchemaVersion: ContractSchemaVersion,
		Command:       command,
		Event:         event,
		Success:       success,
		Data:          data,
		Error:         errInfo,
		Timestamp:     time.Now().UTC().Format(time.RFC3339Nano),
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("marshal ndjson event: %w", err)
	}
	_, err = fmt.Fprintf(e.Stdout, "%s\n", raw)
	return err
}

// EmitResult emits a terminal success or failure event.
func (e *NDJSONEmitter) EmitResult(command string, data any, humanLine string) error {
	return e.EmitEvent(command, "result", true, data, nil, humanLine)
}

// EmitError emits a structured failure event and logs to stderr in human mode.
func (e *NDJSONEmitter) EmitError(command, code, message, details string, data any) error {
	errInfo := &ErrorInfo{
		Code:    code,
		Message: message,
		Details: details,
	}
	human := fmt.Sprintf("[%s] %s", code, message)
	if details != "" {
		human = fmt.Sprintf("%s: %s", human, details)
	}
	if !e.JSONMode && e.Stderr != nil {
		e.mu.Lock()
		_, _ = fmt.Fprintln(e.Stderr, human)
		e.mu.Unlock()
		return nil
	}
	return e.EmitEvent(command, "error", false, data, errInfo, human)
}
