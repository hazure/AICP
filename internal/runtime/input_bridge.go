package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"sync"
	"time"
)

// WineInputFrame represents a single denormalized pixel-coordinate input frame sent to Bionic Wine.
type WineInputFrame struct {
	Type        string  `json:"type"`
	SessionID   string  `json:"sessionId,omitempty"`
	PointerID   int     `json:"pointerId"`
	PixelX      int     `json:"px"`
	PixelY      int     `json:"py"`
	NormX       float64 `json:"normX"`
	NormY       float64 `json:"normY"`
	Pressure    float64 `json:"pressure,omitempty"`
	KeyCode     int     `json:"keyCode,omitempty"`
	KeySym      string  `json:"keySym,omitempty"`
	TimestampMs int64   `json:"timestampMs,omitempty"`
}

// WineInputBridge implements InputSink, translating normalized [0,1] touch/pointer events
// into clamped pixel coordinates for a target logical resolution and writing NDJSON frames.
type WineInputBridge struct {
	id           string
	mu           sync.Mutex
	width        int
	height       int
	writer       io.Writer
	writeTimeout time.Duration
}

// NewWineInputBridge constructs a WineInputBridge bound to writer with logical resolution width x height.
func NewWineInputBridge(id string, width, height int, writer io.Writer) (*WineInputBridge, error) {
	if id == "" {
		return nil, errors.New("WineInputBridge id must be non-empty")
	}
	if width <= 0 || height <= 0 {
		return nil, fmt.Errorf("invalid logical resolution %dx%d", width, height)
	}
	if writer == nil {
		return nil, errors.New("WineInputBridge writer must not be nil")
	}
	return &WineInputBridge{
		id:           id,
		width:        width,
		height:       height,
		writer:       writer,
		writeTimeout: 500 * time.Millisecond,
	}, nil
}

// ID returns the InputSink identifier for Registry registration.
func (b *WineInputBridge) ID() string { return b.id }

// SetResolution updates the logical Wine desktop resolution used for coordinate denormalization.
func (b *WineInputBridge) SetResolution(width, height int) error {
	if width <= 0 || height <= 0 {
		return fmt.Errorf("invalid logical resolution %dx%d", width, height)
	}
	b.mu.Lock()
	b.width = width
	b.height = height
	b.mu.Unlock()
	return nil
}

// ClampNormalizedToPixel maps norm in [0.0, 1.0] into [0, span-1], clamping out-of-range inputs.
func ClampNormalizedToPixel(norm float64, span int) int {
	if span <= 1 {
		return 0
	}
	if norm <= 0.0 || math.IsNaN(norm) {
		return 0
	}
	if norm >= 1.0 {
		return span - 1
	}
	px := int(math.Round(norm * float64(span-1)))
	if px < 0 {
		return 0
	}
	if px >= span {
		return span - 1
	}
	return px
}

// HandleInput validates the incoming InputEvent, converts normalized coordinates to pixels,
// and writes a compact single-line JSON frame to the underlying writer.
func (b *WineInputBridge) HandleInput(ctx context.Context, event InputEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := event.Validate(); err != nil {
		return err
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return err
	}

	frame := WineInputFrame{
		Type:        event.Type,
		SessionID:   event.SessionID,
		PointerID:   event.PointerID,
		NormX:       event.NormX,
		NormY:       event.NormY,
		Pressure:    event.Pressure,
		KeyCode:     event.KeyCode,
		KeySym:      event.KeySym,
		TimestampMs: event.TimestampMs,
	}
	switch event.Type {
	case InputEventTouchDown, InputEventTouchMove, InputEventTouchUp, InputEventTouchCancel, InputEventPointerMove:
		frame.PixelX = ClampNormalizedToPixel(event.NormX, b.width)
		frame.PixelY = ClampNormalizedToPixel(event.NormY, b.height)
	}

	raw, err := json.Marshal(frame)
	if err != nil {
		return fmt.Errorf("marshal wine input frame: %w", err)
	}
	raw = append(raw, '\n')

	if deadliner, ok := b.writer.(interface{ SetWriteDeadline(time.Time) error }); ok && b.writeTimeout > 0 {
		if err := deadliner.SetWriteDeadline(time.Now().Add(b.writeTimeout)); err != nil {
			return fmt.Errorf("set input write deadline: %w", err)
		}
	}

	if _, err := b.writer.Write(raw); err != nil {
		return fmt.Errorf("write wine input frame: %w", err)
	}
	return nil
}
