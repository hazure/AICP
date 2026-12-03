//go:build !windows

package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) {
	return 0, errors.New("broken pipe")
}

func TestDACDisplayServerSCMRightsZeroCopyRelay(t *testing.T) {
	sockDir, err := os.MkdirTemp("", "dacrelay")
	if err != nil {
		t.Fatalf("MkdirTemp failed: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sockPath := filepath.Join(sockDir, "relay.sock")
	var serverErrors []string
	srv, err := StartDACDisplayServer(ctx, "relay-srv", sockPath, nil, func(e error) {
		serverErrors = append(serverErrors, e.Error())
	})
	if err != nil {
		t.Fatalf("StartDACDisplayServer failed: %v", err)
	}
	defer func() { _ = srv.Close() }()

	// 1. Producer sends FD before any consumer subscribes -> server safely closes unclaimed FD without blocking
	pr0, pw0, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe 0 failed: %v", err)
	}
	_, _ = pw0.WriteString("unclaimed")
	_ = pw0.Close()

	ack0, err := SendDisplayMessageWithFDs(sockPath, DisplayControlMessage{
		Type:      DisplayMsgFramePresented,
		SessionID: "s-0",
		Width:     1280,
		Height:    720,
	}, []int{int(pr0.Fd())})
	_ = pr0.Close()
	if err != nil {
		t.Fatalf("SendDisplayMessageWithFDs (no consumer) failed: %v", err)
	}
	if ack0.Type != DisplayMsgAck || !strings.Contains(ack0.Message, "unclaimed") {
		t.Fatalf("unexpected ack0: %+v", ack0)
	}

	// 2. Connect Consumer and relay real pipe FD zero-copy Producer -> DACDisplayServer -> Consumer
	consumer, err := ConnectDACDisplayConsumer(sockPath, "s-relay")
	if err != nil {
		t.Fatalf("ConnectDACDisplayConsumer failed: %v", err)
	}
	defer func() { _ = consumer.Close() }()

	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe failed: %v", err)
	}
	_, _ = pw.WriteString("zero-copy-ahb-frame-data")
	_ = pw.Close()

	ack, err := SendDisplayMessageWithFDs(sockPath, DisplayControlMessage{
		Type:      DisplayMsgFramePresented,
		SessionID: "s-relay",
		Width:     1920,
		Height:    1080,
		Format:    "RGBA8888",
	}, []int{int(pr.Fd())})
	_ = pr.Close()
	if err != nil {
		t.Fatalf("SendDisplayMessageWithFDs failed: %v", err)
	}
	if ack.Type != DisplayMsgAck || !ack.HasFD || ack.Message != "relayed" {
		t.Fatalf("unexpected relay ack: %+v", ack)
	}

	relayedMsg, relayedFDs, err := consumer.ReceiveMessageWithFDs()
	if err != nil {
		t.Fatalf("ReceiveMessageWithFDs failed: %v", err)
	}
	if len(relayedFDs) != 1 || !relayedMsg.HasFD || relayedMsg.Width != 1920 || relayedMsg.Height != 1080 {
		for _, fd := range relayedFDs {
			_ = syscall.Close(fd)
		}
		t.Fatalf("unexpected relayed message/FDs: msg=%+v fds=%v", relayedMsg, relayedFDs)
	}

	f := os.NewFile(uintptr(relayedFDs[0]), "relayed-fd")
	data, readErr := io.ReadAll(f)
	_ = f.Close()
	if readErr != nil {
		t.Fatalf("reading relayed FD failed: %v", readErr)
	}
	if string(data) != "zero-copy-ahb-frame-data" {
		t.Fatalf("relayed FD content mismatch: got %q", string(data))
	}
	if len(serverErrors) == 0 {
		t.Fatal("expected server warning log when unclaimed FD arrived before consumer")
	}
}

func TestWineInputBridgeCoordinatesRegistryAndErrors(t *testing.T) {
	var out bytes.Buffer
	bridge, err := NewWineInputBridge("wine-input-1", 1280, 720, &out)
	if err != nil {
		t.Fatalf("NewWineInputBridge failed: %v", err)
	}

	reg := NewRegistry()
	if err := reg.RegisterInputSink(bridge); err != nil {
		t.Fatalf("RegisterInputSink failed: %v", err)
	}
	if _, ok := reg.GetInputSink("wine-input-1"); !ok {
		t.Fatal("expected wine-input-1 in registry")
	}

	// Test normalized -> pixel conversion (0.5, 0.5) -> (640, 360) approx (round(0.5*1279)=640, round(0.5*719)=360)
	if err := bridge.HandleInput(context.Background(), InputEvent{
		Type:      InputEventTouchDown,
		SessionID: "s-1",
		PointerID: 0,
		NormX:     0.5,
		NormY:     0.5,
		Pressure:  1.0,
	}); err != nil {
		t.Fatalf("HandleInput touch_down failed: %v", err)
	}
	var frame WineInputFrame
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &frame); err != nil {
		t.Fatalf("unmarshal WineInputFrame failed: %v", err)
	}
	if frame.PixelX != 640 || frame.PixelY != 360 || frame.Type != InputEventTouchDown {
		t.Fatalf("unexpected WineInputFrame: %+v", frame)
	}

	// Test clamping helper directly for edge / out-of-range values
	if ClampNormalizedToPixel(-0.2, 1280) != 0 {
		t.Fatal("expected negative norm to clamp to 0")
	}
	if ClampNormalizedToPixel(1.5, 1280) != 1279 {
		t.Fatal("expected >1.0 norm to clamp to 1279")
	}

	// Test cancelled context rejection
	cCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := bridge.HandleInput(cCtx, InputEvent{
		Type:      InputEventTouchUp,
		PointerID: 0,
		NormX:     0.1,
		NormY:     0.1,
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	// Test write failure propagation
	failBridge, err := NewWineInputBridge("wine-input-fail", 1280, 720, failingWriter{})
	if err != nil {
		t.Fatalf("NewWineInputBridge failed: %v", err)
	}
	if err := failBridge.HandleInput(context.Background(), InputEvent{
		Type:      InputEventTouchMove,
		PointerID: 1,
		NormX:     0.2,
		NormY:     0.8,
	}); err == nil || !strings.Contains(err.Error(), "broken pipe") {
		t.Fatalf("expected write error propagation, got %v", err)
	}

	if !reg.UnregisterInputSink("wine-input-1") {
		t.Fatal("expected UnregisterInputSink to return true")
	}
}

func TestBionicEnvInjectsAHBDACLayerVariables(t *testing.T) {
	tmp := t.TempDir()
	wineDir := filepath.Join(tmp, "bionic_wine")
	prefixDir := filepath.Join(tmp, "prefix")
	dacDir := filepath.Join(tmp, "dac_layer")

	built, err := BuildBionicEnv(BionicEnvOptions{
		Session: SessionConfig{
			SessionID:         "ahb-1",
			DisplayBackend:    DisplayBackendAHBDAC,
			DACLayerDir:       dacDir,
			Width:             1280,
			Height:            720,
			DisplaySocketPath: filepath.Join(tmp, "d.sock"),
			InputSocketPath:   filepath.Join(tmp, "i.sock"),
			Fullscreen:        true,
			WineRuntimeDir:    wineDir,
			WinePrefixDir:     prefixDir,
		},
		GPU: GpuProbeResult{DriverKind: GpuDriverBionicTurnip, ICDPath: filepath.Join(wineDir, "turnip.json")},
		BaseEnv: map[string]string{
			"VK_INSTANCE_LAYERS": "VK_LAYER_KHRONOS_validation",
		},
	})
	if err != nil {
		t.Fatalf("BuildBionicEnv failed: %v", err)
	}
	if built.EnvMap[EnvDACEnable] != "1" {
		t.Fatalf("expected %s=1, got %q", EnvDACEnable, built.EnvMap[EnvDACEnable])
	}
	if !strings.Contains(built.EnvMap[EnvVKInstanceLayers], DefaultDACLayerName) ||
		!strings.Contains(built.EnvMap[EnvVKInstanceLayers], "VK_LAYER_KHRONOS_validation") {
		t.Fatalf("unexpected %s: %q", EnvVKInstanceLayers, built.EnvMap[EnvVKInstanceLayers])
	}
	if built.EnvMap[EnvVKLayerPath] != dacDir {
		t.Fatalf("expected %s=%s, got %q", EnvVKLayerPath, dacDir, built.EnvMap[EnvVKLayerPath])
	}
	if built.EnvMap[EnvDACWidth] != "1280" || built.EnvMap[EnvDACHeight] != "720" {
		t.Fatalf("expected 1280x720 DAC dims, got %sx%s", built.EnvMap[EnvDACWidth], built.EnvMap[EnvDACHeight])
	}
}

func TestVkLayerManifestJSONIsValid(t *testing.T) {
	manifestPath := filepath.Join("..", "..", "native", "dac", "VkLayer_aicl_dac.json")
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("read %s failed: %v", manifestPath, err)
	}
	var parsed struct {
		FileFormatVersion string `json:"file_format_version"`
		Layer             struct {
			Name              string            `json:"name"`
			Type              string            `json:"type"`
			LibraryPath       string            `json:"library_path"`
			EnableEnvironment map[string]string `json:"enable_environment"`
		} `json:"layer"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("invalid VkLayer_aicl_dac.json: %v", err)
	}
	if parsed.Layer.Name != DefaultDACLayerName ||
		parsed.Layer.LibraryPath != "./libaicl_dac.so" ||
		parsed.Layer.EnableEnvironment[EnvDACEnable] != "1" {
		t.Fatalf("unexpected layer manifest content: %+v", parsed)
	}
}
