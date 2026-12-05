package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRotateAndOpenWineLogReverseIndexOrderAndRetentionCap(t *testing.T) {
	logDir := t.TempDir()

	writeRun := func(payload string) {
		t.Helper()
		f, path, err := RotateAndOpenWineLog(logDir, DefaultWineLogMaxBackups)
		if err != nil {
			t.Fatalf("RotateAndOpenWineLog failed: %v", err)
		}
		if filepath.Base(path) != WineLogFileName {
			t.Fatalf("expected active log file %q, got %q", WineLogFileName, filepath.Base(path))
		}
		if _, err := f.WriteString(payload); err != nil {
			_ = f.Close()
			t.Fatalf("write payload failed: %v", err)
		}
		if err := f.Close(); err != nil {
			t.Fatalf("close log failed: %v", err)
		}
	}

	readFile := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(logDir, name))
		if err != nil {
			t.Fatalf("read %s failed: %v", name, err)
		}
		return string(b)
	}

	// Run 1: wine.log = run-1
	writeRun("run-1")
	if got := readFile("wine.log"); got != "run-1" {
		t.Fatalf("run 1: expected run-1, got %q", got)
	}

	// Run 2: wine.log -> wine.1.log, new wine.log = run-2
	writeRun("run-2")
	if got := readFile("wine.log"); got != "run-2" {
		t.Fatalf("run 2 wine.log: got %q", got)
	}
	if got := readFile("wine.1.log"); got != "run-1" {
		t.Fatalf("run 2 wine.1.log: got %q", got)
	}

	// Run 3: wine.1.log -> wine.2.log, wine.log -> wine.1.log, new wine.log = run-3
	writeRun("run-3")
	if got := readFile("wine.log"); got != "run-3" {
		t.Fatalf("run 3 wine.log: got %q", got)
	}
	if got := readFile("wine.1.log"); got != "run-2" {
		t.Fatalf("run 3 wine.1.log: got %q", got)
	}
	if got := readFile("wine.2.log"); got != "run-1" {
		t.Fatalf("run 3 wine.2.log: got %q", got)
	}

	// Run 4: wine.2.log -> wine.3.log, wine.1.log -> wine.2.log, wine.log -> wine.1.log, new wine.log = run-4
	writeRun("run-4")
	if got := readFile("wine.log"); got != "run-4" {
		t.Fatalf("run 4 wine.log: got %q", got)
	}
	if got := readFile("wine.1.log"); got != "run-3" {
		t.Fatalf("run 4 wine.1.log: got %q", got)
	}
	if got := readFile("wine.2.log"); got != "run-2" {
		t.Fatalf("run 4 wine.2.log: got %q", got)
	}
	if got := readFile("wine.3.log"); got != "run-1" {
		t.Fatalf("run 4 wine.3.log: got %q", got)
	}

	// Run 5: enforces maxBackups=3 cap (run-1 dropped, wine.4.log never created)
	writeRun("run-5")
	if got := readFile("wine.log"); got != "run-5" {
		t.Fatalf("run 5 wine.log: got %q", got)
	}
	if got := readFile("wine.1.log"); got != "run-4" {
		t.Fatalf("run 5 wine.1.log: got %q", got)
	}
	if got := readFile("wine.2.log"); got != "run-3" {
		t.Fatalf("run 5 wine.2.log: got %q", got)
	}
	if got := readFile("wine.3.log"); got != "run-2" {
		t.Fatalf("run 5 wine.3.log: got %q", got)
	}
	if _, err := os.Stat(filepath.Join(logDir, "wine.4.log")); !os.IsNotExist(err) {
		t.Fatalf("expected wine.4.log absent under maxBackups=3 cap, stat err=%v", err)
	}
}

func TestLayoutDescriptorLogContractAndCustomEnvOnlyWineDebug(t *testing.T) {
	desc, err := BuildComponentLayoutDescriptor("")
	if err != nil {
		t.Fatalf("BuildComponentLayoutDescriptor failed: %v", err)
	}
	if desc.LogConfig == nil {
		t.Fatalf("expected LogConfig declared in layout descriptor")
	}
	if desc.LogConfig.FileName != WineLogFileName || desc.LogConfig.MaxBackups != DefaultWineLogMaxBackups || !desc.LogConfig.EnvDrivenOnly {
		t.Fatalf("unexpected LogConfig: %+v", desc.LogConfig)
	}
	for _, act := range desc.Home.Actions {
		if act.ID == "navigate_settings" || act.ID == "refresh_status" {
			t.Fatalf("unexpected redundant home action %q in layout descriptor", act.ID)
		}
	}
	for _, g := range desc.Settings.Groups {
		for _, item := range g.Items {
			if item.Key == "box64_log" || strings.EqualFold(item.EnvKey, "WINEDEBUG") {
				t.Fatalf("unexpected preset log level item in layout descriptor: %+v", item)
			}
		}
	}

	// Verify BuildBionicEnv does NOT inject preset WINEDEBUG unless passed via ExtraEnv.
	root := t.TempDir()
	wineDir := filepath.Join(root, "bionic_wine")
	prefixDir := filepath.Join(root, "prefix")
	for _, d := range []string{filepath.Join(wineDir, "bin"), filepath.Join(wineDir, "lib"), prefixDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	builtNoOverride, err := BuildBionicEnv(BionicEnvOptions{
		Session: SessionConfig{
			SessionID:      "log-env-default",
			WineRuntimeDir: wineDir,
			WinePrefixDir:  prefixDir,
		},
	})
	if err != nil {
		t.Fatalf("BuildBionicEnv without override failed: %v", err)
	}
	if val, present := builtNoOverride.EnvMap["WINEDEBUG"]; present {
		t.Fatalf("expected WINEDEBUG unset when not provided via custom env, got %q", val)
	}

	builtCustom, err := BuildBionicEnv(BionicEnvOptions{
		Session: SessionConfig{
			SessionID:      "log-env-custom",
			WineRuntimeDir: wineDir,
			WinePrefixDir:  prefixDir,
			ExtraEnv: map[string]string{
				"WINEDEBUG": "+loaddll,+seh",
			},
		},
	})
	if err != nil {
		t.Fatalf("BuildBionicEnv with custom WINEDEBUG failed: %v", err)
	}
	if got := builtCustom.EnvMap["WINEDEBUG"]; got != "+loaddll,+seh" {
		t.Fatalf("expected custom WINEDEBUG preserved verbatim, got %q", got)
	}
}
