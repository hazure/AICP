package runtime

import (
	"context"
	"math"
)

// WaylandInputSink bridges normalized DAC InputEvents directly into a running WaylandStub
// as native wl_pointer and wl_keyboard events.
type WaylandInputSink struct {
	id   string
	stub *WaylandStub
}

// NewWaylandInputSink creates an InputSink backed by stub.
func NewWaylandInputSink(id string, stub *WaylandStub) *WaylandInputSink {
	if id == "" {
		id = "wayland-input"
	}
	return &WaylandInputSink{id: id, stub: stub}
}

// ID returns the InputSink identifier for Registry registration.
func (w *WaylandInputSink) ID() string { return w.id }

// HandleInput converts a normalized InputEvent into Wayland wl_pointer / wl_keyboard events.
func (w *WaylandInputSink) HandleInput(ctx context.Context, event InputEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := event.Validate(); err != nil {
		return err
	}
	if w.stub == nil {
		return nil
	}

	logicalW, logicalH := w.stub.LogicalSize()
	x := clampUnitFloat(event.NormX) * float64(logicalW)
	y := clampUnitFloat(event.NormY) * float64(logicalH)

	switch event.Type {
	case InputEventTouchDown:
		return w.stub.InjectPointerButton(WaylandButtonLeft, true, x, y)
	case InputEventTouchMove, InputEventPointerMove:
		return w.stub.InjectPointerMove(x, y)
	case InputEventTouchUp, InputEventTouchCancel:
		return w.stub.InjectPointerButton(WaylandButtonLeft, false, x, y)
	case InputEventKeyDown:
		if event.KeyCode > 0 {
			return w.stub.InjectKey(uint32(event.KeyCode), true)
		}
		return nil
	case InputEventKeyUp:
		if event.KeyCode > 0 {
			return w.stub.InjectKey(uint32(event.KeyCode), false)
		}
		return nil
	default:
		return nil
	}
}

func clampUnitFloat(v float64) float64 {
	if math.IsNaN(v) || v <= 0 {
		return 0
	}
	if v >= 1 {
		return 1
	}
	return v
}
