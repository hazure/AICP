package runtime

import (
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestBuildBionicEnvAudioDriverModesAndOverridesMerge(t *testing.T) {
	root := t.TempDir()
	wineDir := filepath.Join(root, "bionic_wine")
	prefixDir := filepath.Join(root, "prefix")
	if err := os.MkdirAll(filepath.Join(wineDir, "bin"), 0o755); err != nil {
		t.Fatalf("mkdir wine bin: %v", err)
	}

	hasAudioWarning := func(warnings []string) bool {
		for _, w := range warnings {
			if strings.Contains(strings.ToLower(w), "audio driver:") {
				return true
			}
		}
		return false
	}

	// 1. Default / "0" / "off" / "none" / "disabled" -> disabled + strip PULSE_* + merge ExtraEnv WINEDLLOVERRIDES.
	for _, rawMode := range []string{"", "0", "off", "none", "disabled"} {
		built, err := BuildBionicEnv(BionicEnvOptions{
			Session: SessionConfig{
				WineRuntimeDir: wineDir,
				WinePrefixDir:  prefixDir,
				ExtraEnv: map[string]string{
					EnvAudioDriver:     rawMode,
					"PULSE_SERVER":     "tcp:127.0.0.1:4713",
					"WINEDLLOVERRIDES": "winhttp=n,b",
				},
			},
			BaseEnv: map[string]string{
				"PULSE_SERVER":       "/tmp/stale-pulse.sock",
				"PULSE_RUNTIME_PATH": "/tmp/stale-pulse-dir",
			},
		})
		if err != nil {
			t.Fatalf("BuildBionicEnv mode=%q failed: %v", rawMode, err)
		}
		if built.AudioDriverRequested != AudioDriverDisabled || built.AudioDriverEffective != AudioDriverDisabled {
			t.Fatalf("mode=%q: expected requested=disabled effective=disabled, got req=%q eff=%q",
				rawMode, built.AudioDriverRequested, built.AudioDriverEffective)
		}
		wantOverrides := "d3d11,dxgi=n,b;winepulse.drv,winealsa.drv=d;winhttp=n,b"
		if built.EnvMap["WINEDLLOVERRIDES"] != wantOverrides {
			t.Fatalf("mode=%q: expected WINEDLLOVERRIDES=%q, got %q", rawMode, wantOverrides, built.EnvMap["WINEDLLOVERRIDES"])
		}
		if _, ok := built.EnvMap["PULSE_SERVER"]; ok {
			t.Fatalf("mode=%q: expected PULSE_SERVER stripped", rawMode)
		}
		if _, ok := built.EnvMap["PULSE_RUNTIME_PATH"]; ok {
			t.Fatalf("mode=%q: expected PULSE_RUNTIME_PATH stripped", rawMode)
		}
	}

	// 2. ExtraEnv WINEDLLOVERRIDES updates single DLL without wiping sibling DXVK or audio entries.
	builtPartialOverride, err := BuildBionicEnv(BionicEnvOptions{
		Session: SessionConfig{
			WineRuntimeDir: wineDir,
			WinePrefixDir:  prefixDir,
			AudioDriver:    AudioDriverALSA,
			ExtraEnv: map[string]string{
				EnvAudioDriver:     AudioDriverPulse, // Session.AudioDriver must take precedence
				"WINEDLLOVERRIDES": "d3d11=b;winhttp=n,b",
				"PULSE_SERVER":     "tcp:127.0.0.1:4713",
			},
		},
		BaseEnv: map[string]string{
			"PULSE_RUNTIME_PATH": "/tmp/pulse",
		},
	})
	if err != nil {
		t.Fatalf("BuildBionicEnv alsa partial override failed: %v", err)
	}
	if builtPartialOverride.AudioDriverRequested != AudioDriverALSA || builtPartialOverride.AudioDriverEffective != AudioDriverALSA {
		t.Fatalf("expected SessionConfig.AudioDriver=alsa precedence, got req=%q eff=%q",
			builtPartialOverride.AudioDriverRequested, builtPartialOverride.AudioDriverEffective)
	}
	wantALSAOverrides := "d3d11=b;dxgi=n,b;winealsa.drv=b;winepulse.drv=d;winhttp=n,b"
	if builtPartialOverride.EnvMap["WINEDLLOVERRIDES"] != wantALSAOverrides {
		t.Fatalf("expected merged ALSA WINEDLLOVERRIDES=%q, got %q", wantALSAOverrides, builtPartialOverride.EnvMap["WINEDLLOVERRIDES"])
	}
	if _, ok := builtPartialOverride.EnvMap["PULSE_SERVER"]; ok {
		t.Fatalf("expected PULSE_SERVER stripped in alsa mode")
	}
	if _, ok := builtPartialOverride.EnvMap["PULSE_RUNTIME_PATH"]; ok {
		t.Fatalf("expected PULSE_RUNTIME_PATH stripped in alsa mode")
	}

	// 3. Explicit pulse without reachable server -> gracefully degrades to disabled + Warnings.
	builtPulseNoServer, err := BuildBionicEnv(BionicEnvOptions{
		Session: SessionConfig{
			WineRuntimeDir: wineDir,
			WinePrefixDir:  prefixDir,
			ExtraEnv: map[string]string{
				EnvAudioDriver: "pulseaudio",
				"PULSE_SERVER": "unix:" + filepath.Join(root, "nonexistent-pulse.sock"),
			},
		},
	})
	if err != nil {
		t.Fatalf("BuildBionicEnv pulse fallback failed: %v", err)
	}
	if builtPulseNoServer.AudioDriverRequested != AudioDriverPulse || builtPulseNoServer.AudioDriverEffective != AudioDriverDisabled {
		t.Fatalf("expected pulse->disabled fallback, got req=%q eff=%q",
			builtPulseNoServer.AudioDriverRequested, builtPulseNoServer.AudioDriverEffective)
	}
	if builtPulseNoServer.AudioFallbackReason == "" || !hasAudioWarning(builtPulseNoServer.Warnings) {
		t.Fatalf("expected fallback reason and warning, got reason=%q warnings=%v",
			builtPulseNoServer.AudioFallbackReason, builtPulseNoServer.Warnings)
	}
	if builtPulseNoServer.EnvMap["WINEDLLOVERRIDES"] != "d3d11,dxgi=n,b;winepulse.drv,winealsa.drv=d" {
		t.Fatalf("unexpected degraded pulse WINEDLLOVERRIDES=%q", builtPulseNoServer.EnvMap["WINEDLLOVERRIDES"])
	}
	if _, ok := builtPulseNoServer.EnvMap["PULSE_SERVER"]; ok {
		t.Fatalf("expected dead PULSE_SERVER stripped after degradation")
	}

	// 4. Explicit pulse with tcp: PULSE_SERVER -> pulse active + PULSE_AUTOSPAWN=0.
	builtPulseTCP, err := BuildBionicEnv(BionicEnvOptions{
		Session: SessionConfig{
			WineRuntimeDir: wineDir,
			WinePrefixDir:  prefixDir,
			ExtraEnv: map[string]string{
				EnvAudioDriver: AudioDriverPulse,
				"PULSE_SERVER": "tcp:127.0.0.1:4713",
			},
		},
	})
	if err != nil {
		t.Fatalf("BuildBionicEnv pulse tcp failed: %v", err)
	}
	if builtPulseTCP.AudioDriverEffective != AudioDriverPulse || builtPulseTCP.AudioFallbackReason != "" {
		t.Fatalf("expected effective=pulse with tcp server, got eff=%q reason=%q",
			builtPulseTCP.AudioDriverEffective, builtPulseTCP.AudioFallbackReason)
	}
	if builtPulseTCP.EnvMap["WINEDLLOVERRIDES"] != "d3d11,dxgi=n,b;winepulse.drv=b;winealsa.drv=d" {
		t.Fatalf("unexpected pulse WINEDLLOVERRIDES=%q", builtPulseTCP.EnvMap["WINEDLLOVERRIDES"])
	}
	if builtPulseTCP.EnvMap["PULSE_AUTOSPAWN"] != "0" {
		t.Fatalf("expected PULSE_AUTOSPAWN=0 for pulse mode, got %q", builtPulseTCP.EnvMap["PULSE_AUTOSPAWN"])
	}

	// 5. Auto ("1" / "auto") with neither Pulse nor ALSA -> degrades to disabled with warning.
	builtAutoNone, err := BuildBionicEnv(BionicEnvOptions{
		Session: SessionConfig{
			WineRuntimeDir: wineDir,
			WinePrefixDir:  prefixDir,
			ExtraEnv: map[string]string{
				EnvAudioDriver: "1",
			},
		},
	})
	if err != nil {
		t.Fatalf("BuildBionicEnv auto none failed: %v", err)
	}
	if builtAutoNone.AudioDriverRequested != AudioDriverAuto || builtAutoNone.AudioDriverEffective != AudioDriverDisabled {
		t.Fatalf("expected auto->disabled when neither pulse nor alsa exists, got req=%q eff=%q",
			builtAutoNone.AudioDriverRequested, builtAutoNone.AudioDriverEffective)
	}
	if builtAutoNone.AudioFallbackReason == "" || !hasAudioWarning(builtAutoNone.Warnings) {
		t.Fatalf("expected auto fallback warning, got reason=%q warnings=%v",
			builtAutoNone.AudioFallbackReason, builtAutoNone.Warnings)
	}

	// 6. Auto with winealsa.drv present (and no Pulse) -> selects alsa.
	alsaDrvPath := filepath.Join(wineDir, "lib", "wine", "aarch64-windows", "winealsa.drv")
	if err := os.MkdirAll(filepath.Dir(alsaDrvPath), 0o755); err != nil {
		t.Fatalf("mkdir aarch64-windows: %v", err)
	}
	if err := os.WriteFile(alsaDrvPath, []byte("MZ-winealsa"), 0o644); err != nil {
		t.Fatalf("write winealsa.drv: %v", err)
	}
	builtAutoALSA, err := BuildBionicEnv(BionicEnvOptions{
		Session: SessionConfig{
			WineRuntimeDir: wineDir,
			WinePrefixDir:  prefixDir,
		},
		BaseEnv: map[string]string{
			EnvAudioDriver: AudioDriverAuto,
		},
	})
	if err != nil {
		t.Fatalf("BuildBionicEnv auto alsa failed: %v", err)
	}
	if builtAutoALSA.AudioDriverRequested != AudioDriverAuto || builtAutoALSA.AudioDriverEffective != AudioDriverALSA {
		t.Fatalf("expected auto->alsa when winealsa.drv present, got req=%q eff=%q",
			builtAutoALSA.AudioDriverRequested, builtAutoALSA.AudioDriverEffective)
	}
	if builtAutoALSA.EnvMap["WINEDLLOVERRIDES"] != "d3d11,dxgi=n,b;winealsa.drv=b;winepulse.drv=d" {
		t.Fatalf("unexpected auto alsa WINEDLLOVERRIDES=%q", builtAutoALSA.EnvMap["WINEDLLOVERRIDES"])
	}

	// 7. Auto with real Unix PulseAudio socket present -> prefers pulse over alsa.
	if runtime.GOOS != "windows" {
		sockDir, err := os.MkdirTemp("", "pasock")
		if err != nil {
			t.Fatalf("MkdirTemp: %v", err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
		sockPath := filepath.Join(sockDir, "native")
		ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sockPath, Net: "unix"})
		if err != nil {
			t.Fatalf("ListenUnix pulse mock: %v", err)
		}
		defer func() { _ = ln.Close() }()

		builtAutoPulse, err := BuildBionicEnv(BionicEnvOptions{
			Session: SessionConfig{
				WineRuntimeDir: wineDir,
				WinePrefixDir:  prefixDir,
				ExtraEnv: map[string]string{
					EnvAudioDriver: AudioDriverAuto,
					"PULSE_SERVER": "unix:" + sockPath,
				},
			},
		})
		if err != nil {
			t.Fatalf("BuildBionicEnv auto pulse unix socket failed: %v", err)
		}
		if builtAutoPulse.AudioDriverEffective != AudioDriverPulse {
			t.Fatalf("expected auto to prefer reachable unix pulse socket over alsa, got eff=%q reason=%q",
				builtAutoPulse.AudioDriverEffective, builtAutoPulse.AudioFallbackReason)
		}
		if builtAutoPulse.EnvMap["WINEDLLOVERRIDES"] != "d3d11,dxgi=n,b;winepulse.drv=b;winealsa.drv=d" {
			t.Fatalf("unexpected auto pulse WINEDLLOVERRIDES=%q", builtAutoPulse.EnvMap["WINEDLLOVERRIDES"])
		}
	}
}

func TestEnsureAudioDriverRegistrySwitchIdempotentAndCoexistsWithWayland(t *testing.T) {
	prefix := t.TempDir()
	userReg := filepath.Join(prefix, "user.reg")

	// Seed CRLF user.reg with Graphics=wayland via EnsureWaylandDriverRegistry first.
	if err := os.WriteFile(userReg, []byte("WINE REGISTRY Version 2\r\n\r\n[Software\\\\Other]\r\n\"Keep\"=\"1\"\r\n"), 0o644); err != nil {
		t.Fatalf("seed user.reg: %v", err)
	}
	if _, err := EnsureWaylandDriverRegistry(prefix); err != nil {
		t.Fatalf("EnsureWaylandDriverRegistry failed: %v", err)
	}

	// 1. Write disabled -> "Audio"=""
	changed, err := EnsureAudioDriverRegistry(prefix, AudioDriverDisabled)
	if err != nil || !changed {
		t.Fatalf("EnsureAudioDriverRegistry(disabled) expected changed=true, got changed=%v err=%v", changed, err)
	}
	raw, err := os.ReadFile(userReg)
	if err != nil {
		t.Fatalf("read user.reg: %v", err)
	}
	text := string(raw)
	if !strings.Contains(text, "\r\n") || !strings.Contains(text, `"Graphics"="wayland"`) || !strings.Contains(text, `"Audio"=""`) || !strings.Contains(text, `"Keep"="1"`) {
		t.Fatalf("unexpected user.reg after disabled audio write:\n%s", text)
	}

	// 2. Idempotent repeat
	changed, err = EnsureAudioDriverRegistry(prefix, "0")
	if err != nil || changed {
		t.Fatalf("expected idempotent disabled call changed=false, got changed=%v err=%v", changed, err)
	}

	// 3. Switch to alsa, then pulse, then back to disabled
	for _, tc := range []struct {
		input string
		want  string
	}{
		{AudioDriverALSA, `"Audio"="alsa"`},
		{AudioDriverPulse, `"Audio"="pulse"`},
		{AudioDriverDisabled, `"Audio"=""`},
	} {
		changed, err = EnsureAudioDriverRegistry(prefix, tc.input)
		if err != nil || !changed {
			t.Fatalf("switch to %q expected changed=true, got changed=%v err=%v", tc.input, changed, err)
		}
		raw, err = os.ReadFile(userReg)
		if err != nil {
			t.Fatalf("read user.reg: %v", err)
		}
		if !strings.Contains(string(raw), tc.want) || !strings.Contains(string(raw), `"Graphics"="wayland"`) {
			t.Fatalf("after switch %q expected %s and Graphics=wayland, got:\n%s", tc.input, tc.want, string(raw))
		}
	}

	// 4. Unsupported driver value returns error
	if _, err := EnsureAudioDriverRegistry(prefix, "bogus-audio"); err == nil {
		t.Fatalf("expected error for unsupported audio driver value")
	}
}

type audioInspectingRunner struct {
	mu                sync.Mutex
	wineserverUserReg string
	winebootUserReg   string
	winebootOverrides string
	gameOverrides     string
	gamePulseServer   string
	gameHasPulse      bool
}

func (r *audioInspectingRunner) Start(_ context.Context, spec CommandSpec) (ManagedProcess, error) {
	proc := &fakeManagedProc{pid: 6160, waitCh: make(chan error, 1)}
	base := filepath.Base(spec.Path)
	switch {
	case base == "wineserver":
		if len(spec.Args) > 0 && spec.Args[0] == "-k" {
			proc.waitCh <- nil
			return proc, nil
		}
		raw, _ := os.ReadFile(filepath.Join(spec.Dir, "user.reg"))
		r.mu.Lock()
		r.wineserverUserReg = string(raw)
		r.mu.Unlock()
	case len(spec.Args) > 0 && spec.Args[0] == "wineboot":
		raw, _ := os.ReadFile(filepath.Join(spec.Dir, "user.reg"))
		r.mu.Lock()
		r.winebootUserReg = string(raw)
		r.winebootOverrides = extractEnvValue(spec.Env, "WINEDLLOVERRIDES")
		r.mu.Unlock()
		go func() {
			_ = os.WriteFile(filepath.Join(spec.Dir, ".update-timestamp"), []byte("12345\n"), 0o644)
			_ = os.WriteFile(filepath.Join(spec.Dir, "system.reg"), []byte("WINE REGISTRY Version 2\n"), 0o644)
			if spec.Stderr != nil {
				_, _ = io.WriteString(spec.Stderr, "wineboot converged\n")
			}
			proc.waitCh <- nil
		}()
	default:
		pulseVal := extractEnvValue(spec.Env, "PULSE_SERVER")
		hasPulse := false
		for _, kv := range spec.Env {
			if strings.HasPrefix(kv, "PULSE_SERVER=") {
				hasPulse = true
				break
			}
		}
		r.mu.Lock()
		r.gameOverrides = extractEnvValue(spec.Env, "WINEDLLOVERRIDES")
		r.gamePulseServer = pulseVal
		r.gameHasPulse = hasPulse
		r.mu.Unlock()
		go func() {
			proc.waitCh <- nil
		}()
	}
	return proc, nil
}

func TestSupervisorLaunchAudioRegistryPreInitWinebootDisableAndNonFatalFallback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX/Wayland supervisor launch test targets Unix/Android Bionic host")
	}

	root, err := os.MkdirTemp("", "audsup")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })

	wineDir := filepath.Join(root, "bionic_wine")
	gameDir := filepath.Join(root, "game")
	for _, d := range []string{filepath.Join(wineDir, "bin"), gameDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	exePath := filepath.Join(gameDir, "stub.exe")
	if err := os.WriteFile(exePath, []byte("MZ"), 0o644); err != nil {
		t.Fatalf("write exe: %v", err)
	}

	// Case 1: Pulse requested with no reachable PulseAudio daemon -> non-fatal fallback to disabled,
	// user.reg written before wineserver/InitPrefix, wineboot disables audio drivers.
	prefix1 := filepath.Join(root, "prefix_pulse_fallback")
	var stdout1, stderr1 bytes.Buffer
	runner1 := &audioInspectingRunner{}
	sup1 := NewSupervisor(runner1, fakeProbe{}, NewRegistry(), NewNDJSONEmitter(&stdout1, &stderr1, true))
	sup1.GracePeriod = 200 * time.Millisecond

	res1, err := sup1.Launch(context.Background(), SessionConfig{
		SessionID:      "audio-pulse-fallback",
		WineRuntimeDir: wineDir,
		WinePrefixDir:  prefix1,
		GameRootDir:    gameDir,
		ExecutablePath: exePath,
		ExtraEnv: map[string]string{
			EnvAudioDriver: AudioDriverPulse,
			"PULSE_SERVER": "/nonexistent/pulse.sock",
		},
	}, map[string]string{})
	if err != nil {
		t.Fatalf("expected Launch to succeed with non-fatal pulse fallback, got: %v\nstderr:\n%s", err, stderr1.String())
	}
	if res1 == nil || res1.ExitCode != 0 {
		t.Fatalf("unexpected LaunchResult: %+v", res1)
	}
	if stdout1.Len() != 0 {
		t.Fatalf("expected pure stdout in --json mode, got %q", stdout1.String())
	}
	if !strings.Contains(stderr1.String(), "[BIONIC][AUDIO] requested=pulse effective=disabled") {
		t.Fatalf("expected [BIONIC][AUDIO] log on stderr, got:\n%s", stderr1.String())
	}
	if !strings.Contains(stderr1.String(), "[BIONIC][AUDIO][WARN]") {
		t.Fatalf("expected [BIONIC][AUDIO][WARN] fallback log on stderr, got:\n%s", stderr1.String())
	}

	runner1.mu.Lock()
	wsReg1 := runner1.wineserverUserReg
	wbReg1 := runner1.winebootUserReg
	wbOvr1 := runner1.winebootOverrides
	gameOvr1 := runner1.gameOverrides
	gameHasPulse1 := runner1.gameHasPulse
	runner1.mu.Unlock()

	for label, reg := range map[string]string{"wineserver": wsReg1, "wineboot": wbReg1} {
		if !strings.Contains(reg, `"Graphics"="wayland"`) || !strings.Contains(reg, `"Audio"=""`) {
			t.Fatalf("expected user.reg at %s to have Graphics=wayland and Audio=\"\", got:\n%s", label, reg)
		}
	}
	if wbOvr1 != "mscoree,mshtml,winepulse.drv,winealsa.drv=d" {
		t.Fatalf("expected wineboot WINEDLLOVERRIDES to disable pulse & alsa, got %q", wbOvr1)
	}
	if gameOvr1 != "d3d11,dxgi=n,b;winepulse.drv,winealsa.drv=d" {
		t.Fatalf("expected degraded game WINEDLLOVERRIDES, got %q", gameOvr1)
	}
	if gameHasPulse1 {
		t.Fatalf("expected stale PULSE_SERVER stripped from game process env")
	}

	// Case 2: Explicit ALSA -> user.reg has Audio="alsa" before wineserver/InitPrefix,
	// wineboot still disables audio drivers, game process uses winealsa.drv=b;winepulse.drv=d.
	prefix2 := filepath.Join(root, "prefix_alsa")
	var stdout2, stderr2 bytes.Buffer
	runner2 := &audioInspectingRunner{}
	sup2 := NewSupervisor(runner2, fakeProbe{}, NewRegistry(), NewNDJSONEmitter(&stdout2, &stderr2, true))
	sup2.GracePeriod = 200 * time.Millisecond

	if _, err := sup2.Launch(context.Background(), SessionConfig{
		SessionID:      "audio-alsa",
		WineRuntimeDir: wineDir,
		WinePrefixDir:  prefix2,
		GameRootDir:    gameDir,
		ExecutablePath: exePath,
		AudioDriver:    AudioDriverALSA,
	}, map[string]string{"PULSE_SERVER": "tcp:127.0.0.1:4713"}); err != nil {
		t.Fatalf("expected ALSA Launch to succeed, got: %v\nstderr:\n%s", err, stderr2.String())
	}

	runner2.mu.Lock()
	wsReg2 := runner2.wineserverUserReg
	wbReg2 := runner2.winebootUserReg
	wbOvr2 := runner2.winebootOverrides
	gameOvr2 := runner2.gameOverrides
	gameHasPulse2 := runner2.gameHasPulse
	runner2.mu.Unlock()

	for label, reg := range map[string]string{"wineserver": wsReg2, "wineboot": wbReg2} {
		if !strings.Contains(reg, `"Graphics"="wayland"`) || !strings.Contains(reg, `"Audio"="alsa"`) {
			t.Fatalf("expected user.reg at %s to have Graphics=wayland and Audio=alsa, got:\n%s", label, reg)
		}
	}
	if wbOvr2 != "mscoree,mshtml,winepulse.drv,winealsa.drv=d" {
		t.Fatalf("expected wineboot WINEDLLOVERRIDES to disable audio drivers, got %q", wbOvr2)
	}
	if gameOvr2 != "d3d11,dxgi=n,b;winealsa.drv=b;winepulse.drv=d" {
		t.Fatalf("expected ALSA game WINEDLLOVERRIDES, got %q", gameOvr2)
	}
	if gameHasPulse2 {
		t.Fatalf("expected PULSE_SERVER stripped in ALSA mode")
	}
}
