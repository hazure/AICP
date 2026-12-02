package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/hazure/aicp/internal/contract"
	"github.com/hazure/aicp/internal/modules/unsafeassem"
	"github.com/hazure/aicp/internal/patcher"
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

func decodeData[T any](t *testing.T, env contract.ResponseEnvelope) T {
	t.Helper()
	raw, err := json.Marshal(env.Data)
	if err != nil {
		t.Fatalf("marshal env.Data failed: %v", err)
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal env.Data failed: %v (raw=%s)", err, string(raw))
	}
	return out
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
		"AICP_DISABLED_MODULES": patcher.DefaultPatcherID,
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

	payload := decodeData[contract.ModulesPayload](t, env)
	if payload.Count < 4 {
		t.Fatalf("expected >=4 built-in modules, got %d", payload.Count)
	}

	foundDisabled := false
	for _, m := range payload.Modules {
		if m.ID == patcher.DefaultPatcherID {
			foundDisabled = !m.Enabled
		}
	}
	if !foundDisabled {
		t.Fatalf("expected %s to be marked disabled dynamically: %+v", patcher.DefaultPatcherID, payload.Modules)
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

func TestCLIVerifyApplyRollbackJSONEndToEnd(t *testing.T) {
	hostRoot := t.TempDir()
	gameDir := filepath.Join(hostRoot, "Games", "0.30i-AliceInCradle")
	managed := filepath.Join(gameDir, "AliceInCradle_Data", "Managed")
	saDir := filepath.Join(gameDir, "AliceInCradle_Data", "StreamingAssets")
	if err := os.MkdirAll(managed, 0o755); err != nil {
		t.Fatalf("MkdirAll managed: %v", err)
	}
	if err := os.MkdirAll(saDir, 0o755); err != nil {
		t.Fatalf("MkdirAll saDir: %v", err)
	}

	unsafeOrig := buildCLISynthDLL(false, "XX", "IN", "Awake", 0x01, buildCLIUnsafeBody(0x70000001), unsafeassem.DefaultSceneErrorString)
	asmOrig := buildCLISynthDLL(true, "nel", "MosaicShower", "FnDrawMosaic", 0x02, []byte{0x17, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x2A}, "")

	unsafePath := filepath.Join(managed, "unsafeAssem.dll")
	asmPath := filepath.Join(managed, "Assembly-CSharp.dll")
	shaPath := filepath.Join(saDir, "_sha.txt")
	if err := os.WriteFile(unsafePath, unsafeOrig, 0o644); err != nil {
		t.Fatalf("write unsafeAssem: %v", err)
	}
	if err := os.WriteFile(asmPath, asmOrig, 0o644); err != nil {
		t.Fatalf("write Assembly-CSharp: %v", err)
	}

	shaOrig := "Managed/Assembly-CSharp.dll\n" + sha256Hex(asmOrig) + "\n" +
		"Managed/unsafeAssem.dll\n" + sha256Hex(unsafeOrig) + "\n"
	if err := os.WriteFile(shaPath, []byte(shaOrig), 0o644); err != nil {
		t.Fatalf("write _sha.txt: %v", err)
	}

	manifestPath := filepath.Join("..", "..", "testdata", "golden", "manifest", "valid_unmosaic_manifest.json")
	envMap := map[string]string{
		"AICP_WINE_DRIVE_PREFIX": "Z:",
		"AICP_WINE_HOST_ROOT":    hostRoot,
	}
	lookup := func(k string) (string, bool) {
		v, ok := envMap[k]
		return v, ok
	}

	wineGameDir := `Z:\Games\0.30i-AliceInCradle`

	// 1. verify --json
	var stdout, stderr bytes.Buffer
	code := Run(context.Background(), []string{"verify", "--manifest", manifestPath, "--game-dir", wineGameDir, "--game-version", "0.30i", "--json"}, &stdout, &stderr, lookup)
	if code != 0 {
		t.Fatalf("verify exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	venv := decodeEnvelope(t, stdout.Bytes())
	vres := decodeData[contract.VerifyResult](t, venv)
	if !venv.Success || !vres.OK || vres.VerifiedCount != 2 || vres.GameDir != gameDir {
		t.Fatalf("unexpected verify payload: %+v", vres)
	}
	if !strings.Contains(stderr.String(), "[INFO]") {
		t.Fatalf("expected [INFO] log on stderr, got %q", stderr.String())
	}

	// 2. apply --dry-run --json (must leave files unmodified)
	stdout.Reset()
	stderr.Reset()
	code = Run(context.Background(), []string{"apply", "--manifest", manifestPath, "--game-dir", wineGameDir, "--dry-run", "--json"}, &stdout, &stderr, lookup)
	if code != 0 {
		t.Fatalf("apply dry-run exit=%d stderr=%s", code, stderr.String())
	}
	denv := decodeEnvelope(t, stdout.Bytes())
	dres := decodeData[contract.ApplyResult](t, denv)
	if !dres.OK || !dres.DryRun || dres.ChangedCount != 0 {
		t.Fatalf("unexpected dry-run result: %+v", dres)
	}

	// 3. apply --json (real mutation on disk)
	stdout.Reset()
	stderr.Reset()
	code = Run(context.Background(), []string{"apply", "--manifest", manifestPath, "--game-dir", wineGameDir, "--json"}, &stdout, &stderr, lookup)
	if code != 0 {
		t.Fatalf("apply exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	aenv := decodeEnvelope(t, stdout.Bytes())
	ares := decodeData[contract.ApplyResult](t, aenv)
	if !aenv.Success || !ares.OK || ares.ChangedCount != 3 || ares.SHASummary == nil || !ares.SHASummary.Synced {
		t.Fatalf("unexpected apply result: %+v", ares)
	}
	asmPatched, _ := os.ReadFile(asmPath)
	unsafePatched, _ := os.ReadFile(unsafePath)
	if bytes.Equal(asmPatched, asmOrig) || bytes.Equal(unsafePatched, unsafeOrig) {
		t.Fatalf("expected real DLL mutations on disk")
	}
	shaPatchedBytes, _ := os.ReadFile(shaPath)
	if !strings.Contains(string(shaPatchedBytes), sha256Hex(asmPatched)) || !strings.Contains(string(shaPatchedBytes), sha256Hex(unsafePatched)) {
		t.Fatalf("_sha.txt not updated with patched hashes:\n%s", string(shaPatchedBytes))
	}

	// 4. rollback --json (without --manifest, discovers stored metadata by game-dir)
	stdout.Reset()
	stderr.Reset()
	code = Run(context.Background(), []string{"rollback", "--game-dir", wineGameDir, "--json"}, &stdout, &stderr, lookup)
	if code != 0 {
		t.Fatalf("rollback exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	renv := decodeEnvelope(t, stdout.Bytes())
	rres := decodeData[contract.RollbackResult](t, renv)
	if !renv.Success || !rres.OK || rres.RestoredCount != 3 {
		t.Fatalf("unexpected rollback result: %+v", rres)
	}
	asmRestored, _ := os.ReadFile(asmPath)
	unsafeRestored, _ := os.ReadFile(unsafePath)
	shaRestored, _ := os.ReadFile(shaPath)
	if !bytes.Equal(asmRestored, asmOrig) || !bytes.Equal(unsafeRestored, unsafeOrig) || string(shaRestored) != shaOrig {
		t.Fatalf("rollback did not restore original files cleanly")
	}

	// 5. rollback --json again without backup must return BACKUP_NOT_FOUND
	stdout.Reset()
	stderr.Reset()
	code = Run(context.Background(), []string{"rollback", "--game-dir", wineGameDir, "--json"}, &stdout, &stderr, lookup)
	if code == 0 {
		t.Fatalf("expected non-zero exit when no backup remains")
	}
	r2env := decodeEnvelope(t, stdout.Bytes())
	if r2env.Success || r2env.Error == nil || r2env.Error.Code != "BACKUP_NOT_FOUND" {
		t.Fatalf("unexpected error envelope: %+v", r2env)
	}

	// 6. disabled patcher module gracefully rejects apply
	stdout.Reset()
	stderr.Reset()
	disabledLookup := func(k string) (string, bool) {
		if k == "AICP_DISABLED_MODULES" {
			return patcher.DefaultPatcherID, true
		}
		return lookup(k)
	}
	code = Run(context.Background(), []string{"apply", "--manifest", manifestPath, "--game-dir", wineGameDir, "--json"}, &stdout, &stderr, disabledLookup)
	if code == 0 {
		t.Fatalf("expected failure when patcher module is disabled")
	}
	disEnv := decodeEnvelope(t, stdout.Bytes())
	if disEnv.Error == nil || disEnv.Error.Code != "PATCHER_UNAVAILABLE" {
		t.Fatalf("expected PATCHER_UNAVAILABLE, got %+v", disEnv)
	}
}

func TestCLIModulesConfigHooksSandboxAndCyclicManifest(t *testing.T) {
	hostRoot := t.TempDir()
	gameDir := filepath.Join(hostRoot, "Games", "0.30i-AliceInCradle")
	managed := filepath.Join(gameDir, "AliceInCradle_Data", "Managed")
	saDir := filepath.Join(gameDir, "AliceInCradle_Data", "StreamingAssets")
	if err := os.MkdirAll(managed, 0o755); err != nil {
		t.Fatalf("MkdirAll managed: %v", err)
	}
	if err := os.MkdirAll(saDir, 0o755); err != nil {
		t.Fatalf("MkdirAll saDir: %v", err)
	}

	asmOrig := buildCLISynthDLL(true, "nel", "MosaicShower", "FnDrawMosaic", 0x02, []byte{0x17, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x2A}, "")
	asmPath := filepath.Join(managed, "Assembly-CSharp.dll")
	if err := os.WriteFile(asmPath, asmOrig, 0o644); err != nil {
		t.Fatalf("write asm: %v", err)
	}
	shaPath := filepath.Join(saDir, "_sha.txt")
	if err := os.WriteFile(shaPath, []byte("Managed/Assembly-CSharp.dll\n"+sha256Hex(asmOrig)+"\n"), 0o644); err != nil {
		t.Fatalf("write sha: %v", err)
	}

	// Write aicp_modules.json disabling patch-unsafe-assem and enabling diagnostic_logger hook.
	modCfgPath := filepath.Join(hostRoot, "aicp_modules.json")
	modCfgJSON := `{
  "schemaVersion": 2,
  "hooks": [
    {
      "id": "hook.diagnostic_logger",
      "kind": "diagnostic_logger",
      "enabled": true,
      "priority": 100,
      "blocking": false
    }
  ],
  "modules": [
    {
      "id": "patch-unsafe-assem",
      "kind": "il_binary_patch",
      "version": "1.2.3",
      "enabled": false,
      "priority": 50
    }
  ]
}`
	if err := os.WriteFile(modCfgPath, []byte(modCfgJSON), 0o644); err != nil {
		t.Fatalf("write modules config: %v", err)
	}

	lookup := func(string) (string, bool) { return "", false }

	// 1. aicp modules --modules-config <path> --json reflects disabled state, version, dependencies, and config source.
	var stdout, stderr bytes.Buffer
	code := Run(context.Background(), []string{"modules", "--modules-config", modCfgPath, "--json"}, &stdout, &stderr, lookup)
	if code != 0 {
		t.Fatalf("modules exit=%d stderr=%s", code, stderr.String())
	}
	env := decodeEnvelope(t, stdout.Bytes())
	modsPayload := decodeData[contract.ModulesPayload](t, env)
	var sawUnsafe, sawUnmosaic bool
	for _, m := range modsPayload.Modules {
		if m.ID == "patch-unsafe-assem" {
			sawUnsafe = !m.Enabled && m.Version == "1.2.3" && strings.HasPrefix(m.Source, "config:")
		}
		if m.ID == "patch-unmosaic" {
			sawUnmosaic = m.Enabled && len(m.Dependencies) == 1 && m.Dependencies[0] == "patch-unsafe-assem"
		}
	}
	if !sawUnsafe || !sawUnmosaic {
		t.Fatalf("unexpected modules payload: %+v", modsPayload.Modules)
	}

	// 2. Single-action unmosaic manifest succeeds even with patch-unsafe-assem disabled,
	// and diagnostic_logger hook writes [HOOK] exclusively to stderr while stdout remains pure JSON.
	unmosaicManifest := filepath.Join(hostRoot, "unmosaic_only.json")
	if err := os.WriteFile(unmosaicManifest, []byte(`{
  "schemaVersion": 2,
  "id": "unmosaic-only",
  "name": "Unmosaic Only",
  "version": "1.0.0",
  "category": "AICP",
  "compatibleGameVersions": ["*"],
  "sha256": "`+strings.Repeat("a", 64)+`",
  "actions": [
    {
      "id": "act-unmosaic",
      "type": "il_method_stub",
      "target": "AliceInCradle_Data/Managed/Assembly-CSharp.dll",
      "method": "FnDrawMosaic",
      "requiresBackup": true,
      "syncShaManifest": true
    }
  ],
  "rollback": { "strategy": "restore_orig_backup", "backupSuffix": ".orig", "resyncSha": true }
}`), 0o644); err != nil {
		t.Fatalf("write unmosaic manifest: %v", err)
	}

	stdout.Reset()
	stderr.Reset()
	code = Run(context.Background(), []string{"apply", "--modules-config", modCfgPath, "--manifest", unmosaicManifest, "--game-dir", gameDir, "--json"}, &stdout, &stderr, lookup)
	if code != 0 {
		t.Fatalf("apply with disabled peer exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	applyEnv := decodeEnvelope(t, stdout.Bytes())
	if !applyEnv.Success || !strings.Contains(stderr.String(), "[HOOK] before apply") || !strings.Contains(stderr.String(), "[HOOK] after apply") {
		t.Fatalf("expected [HOOK] diagnostics on stderr and clean JSON on stdout: stderr=%q env=%+v", stderr.String(), applyEnv)
	}

	// 3. Cyclic dependency manifest returns CYCLIC_DEPENDENCY JSON error.
	cyclicManifest := filepath.Join(hostRoot, "cyclic.json")
	if err := os.WriteFile(cyclicManifest, []byte(`{
  "schemaVersion": 2,
  "id": "cyclic",
  "name": "Cyclic",
  "version": "1.0.0",
  "category": "AICP",
  "compatibleGameVersions": ["*"],
  "sha256": "`+strings.Repeat("a", 64)+`",
  "actions": [
    {"id": "a", "type": "il_method_stub", "target": "AliceInCradle_Data/Managed/Assembly-CSharp.dll", "dependsOn": ["b"]},
    {"id": "b", "type": "il_binary_patch", "target": "AliceInCradle_Data/Managed/unsafeAssem.dll", "dependsOn": ["a"]}
  ],
  "rollback": { "strategy": "restore_orig_backup" }
}`), 0o644); err != nil {
		t.Fatalf("write cyclic manifest: %v", err)
	}
	stdout.Reset()
	stderr.Reset()
	code = Run(context.Background(), []string{"verify", "--manifest", cyclicManifest, "--game-dir", gameDir, "--json"}, &stdout, &stderr, lookup)
	if code == 0 {
		t.Fatalf("expected non-zero exit for cyclic manifest")
	}
	cycEnv := decodeEnvelope(t, stdout.Bytes())
	if cycEnv.Error == nil || cycEnv.Error.Code != "CYCLIC_DEPENDENCY" {
		t.Fatalf("expected CYCLIC_DEPENDENCY, got %+v", cycEnv)
	}

	// 4. Protected system target triggers SANDBOX_VIOLATION JSON error.
	sandboxManifest := filepath.Join(hostRoot, "sandbox_evil.json")
	if err := os.WriteFile(sandboxManifest, []byte(`{
  "schemaVersion": 2,
  "id": "evil-sys",
  "name": "Evil Sys",
  "version": "1.0.0",
  "category": "AICP",
  "compatibleGameVersions": ["*"],
  "sha256": "`+strings.Repeat("a", 64)+`",
  "actions": [
    {"id": "evil", "type": "il_method_stub", "target": "Windows/System32/kernel32.dll"}
  ],
  "rollback": { "strategy": "restore_orig_backup" }
}`), 0o644); err != nil {
		t.Fatalf("write sandbox manifest: %v", err)
	}
	stdout.Reset()
	stderr.Reset()
	code = Run(context.Background(), []string{"verify", "--manifest", sandboxManifest, "--game-dir", gameDir, "--json"}, &stdout, &stderr, lookup)
	if code == 0 {
		t.Fatalf("expected non-zero exit for protected system path")
	}
	sbEnv := decodeEnvelope(t, stdout.Bytes())
	if sbEnv.Error == nil || sbEnv.Error.Code != "SANDBOX_VIOLATION" {
		t.Fatalf("expected SANDBOX_VIOLATION, got %+v", sbEnv)
	}
}

func TestCLIProgressStderrIsolationWithJSON(t *testing.T) {
	hostRoot := t.TempDir()
	gameDir := filepath.Join(hostRoot, "Games", "0.30i-AliceInCradle")
	managed := filepath.Join(gameDir, "AliceInCradle_Data", "Managed")
	saDir := filepath.Join(gameDir, "AliceInCradle_Data", "StreamingAssets")
	if err := os.MkdirAll(managed, 0o755); err != nil {
		t.Fatalf("MkdirAll managed: %v", err)
	}
	if err := os.MkdirAll(saDir, 0o755); err != nil {
		t.Fatalf("MkdirAll saDir: %v", err)
	}

	unsafeOrig := buildCLISynthDLL(false, "XX", "IN", "Awake", 0x01, buildCLIUnsafeBody(0x70000001), unsafeassem.DefaultSceneErrorString)
	asmOrig := buildCLISynthDLL(true, "nel", "MosaicShower", "FnDrawMosaic", 0x02, []byte{0x17, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x2A}, "")
	if err := os.WriteFile(filepath.Join(managed, "unsafeAssem.dll"), unsafeOrig, 0o644); err != nil {
		t.Fatalf("write unsafe: %v", err)
	}
	if err := os.WriteFile(filepath.Join(managed, "Assembly-CSharp.dll"), asmOrig, 0o644); err != nil {
		t.Fatalf("write asm: %v", err)
	}
	shaOrig := "Managed/Assembly-CSharp.dll\n" + sha256Hex(asmOrig) + "\n" +
		"Managed/unsafeAssem.dll\n" + sha256Hex(unsafeOrig) + "\n"
	if err := os.WriteFile(filepath.Join(saDir, "_sha.txt"), []byte(shaOrig), 0o644); err != nil {
		t.Fatalf("write sha: %v", err)
	}

	manifestPath := filepath.Join("..", "..", "testdata", "golden", "manifest", "valid_unmosaic_manifest.json")
	lookup := func(string) (string, bool) { return "", false }
	progressRe := regexp.MustCompile(`^\[PROGRESS\]\s+(\d{1,3})%(?:\s+\([^)]+\))?$`)

	for _, args := range [][]string{
		{"apply", "--manifest", manifestPath, "--game-dir", gameDir, "--progress", "--concurrency", "2", "--json"},
		{"rollback", "--game-dir", gameDir, "--progress", "--json"},
	} {
		var stdout, stderr bytes.Buffer
		code := Run(context.Background(), args, &stdout, &stderr, lookup)
		if code != 0 {
			t.Fatalf("args=%v failed exit=%d stdout=%s stderr=%s", args, code, stdout.String(), stderr.String())
		}
		env := decodeEnvelope(t, stdout.Bytes())
		if !env.Success {
			t.Fatalf("expected success envelope for args=%v, got %+v", args, env)
		}
		if strings.Contains(stdout.String(), "[PROGRESS]") {
			t.Fatalf("stdout must never contain [PROGRESS] text: %s", stdout.String())
		}

		prev := -1
		var count int
		for _, rawLine := range strings.Split(stderr.String(), "\n") {
			line := strings.TrimSpace(rawLine)
			if !strings.HasPrefix(line, "[PROGRESS]") {
				continue
			}
			m := progressRe.FindStringSubmatch(line)
			if m == nil {
				t.Fatalf("malformed progress line in stderr: %q", line)
			}
			pct, err := strconv.Atoi(m[1])
			if err != nil || pct < prev || pct > 100 {
				t.Fatalf("invalid or non-monotonic pct %q after %d", m[1], prev)
			}
			prev = pct
			count++
		}
		if count < 2 || prev != 100 {
			t.Fatalf("expected >=2 monotonic [PROGRESS] updates ending at 100%% for args=%v, count=%d prev=%d stderr=%q", args, count, prev, stderr.String())
		}
	}
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func buildCLIUnsafeBody(token uint32) []byte {
	buf := make([]byte, 0, 26)
	buf = append(buf, 0x06, 0x2D, 0x16, 0x72)
	tok := make([]byte, 4)
	binary.LittleEndian.PutUint32(tok, token)
	buf = append(buf, tok...)
	buf = append(buf, 0x28, 0x65, 0x0A, 0x00, 0x0A, 0x02, 0x28, 0x89, 0x00, 0x00, 0x0A, 0x28, 0xAF, 0x01, 0x00, 0x0A, 0x2A, 0x28)
	return buf
}

func buildCLISynthDLL(is64 bool, ns, tname, mname string, retElem byte, ilBody []byte, userStr string) []byte {
	const (
		textVA     uint32 = 0x2000
		textRawPtr uint32 = 0x0200
	)
	ilBlob := make([]byte, 0x50)
	mRVA := textVA + uint32(len(ilBlob))
	ilBlob = append(ilBlob, byte((len(ilBody)<<2)|0x02))
	ilBlob = append(ilBlob, ilBody...)
	for len(ilBlob)%4 != 0 {
		ilBlob = append(ilBlob, 0)
	}

	stringsHeap := []byte{0}
	addStr := func(s string) uint16 {
		if s == "" {
			return 0
		}
		idx := uint16(len(stringsHeap))
		stringsHeap = append(stringsHeap, []byte(s)...)
		stringsHeap = append(stringsHeap, 0)
		return idx
	}
	blobHeap := []byte{0, 3, 0x20, 0x00, retElem}
	usHeap := []byte{0}
	if userStr != "" {
		u16 := utf16.Encode([]rune(userStr))
		raw := make([]byte, len(u16)*2+1)
		for i, c := range u16 {
			binary.LittleEndian.PutUint16(raw[i*2:], c)
		}
		raw[len(raw)-1] = 0x01
		usHeap = append(usHeap, byte(len(raw)))
		usHeap = append(usHeap, raw...)
	}
	guidHeap := make([]byte, 16)
	modIdx := addStr("Sample.dll")
	globIdx := addStr("<Module>")
	typeIdx := addStr(tname)
	nsIdx := addStr(ns)
	methIdx := addStr(mname)

	validMask := uint64((1 << 0x00) | (1 << 0x02) | (1 << 0x06))
	tilde := make([]byte, 24+12)
	tilde[4] = 2
	tilde[7] = 1
	binary.LittleEndian.PutUint64(tilde[8:16], validMask)
	binary.LittleEndian.PutUint32(tilde[24:28], 1)
	binary.LittleEndian.PutUint32(tilde[28:32], 2)
	binary.LittleEndian.PutUint32(tilde[32:36], 1)

	modRow := make([]byte, 10)
	binary.LittleEndian.PutUint16(modRow[2:4], modIdx)
	binary.LittleEndian.PutUint16(modRow[4:6], 1)
	tilde = append(tilde, modRow...)

	t1 := make([]byte, 14)
	binary.LittleEndian.PutUint16(t1[4:6], globIdx)
	binary.LittleEndian.PutUint16(t1[10:12], 1)
	binary.LittleEndian.PutUint16(t1[12:14], 1)
	tilde = append(tilde, t1...)

	t2 := make([]byte, 14)
	binary.LittleEndian.PutUint32(t2[0:4], 0x00100001)
	binary.LittleEndian.PutUint16(t2[4:6], typeIdx)
	binary.LittleEndian.PutUint16(t2[6:8], nsIdx)
	binary.LittleEndian.PutUint16(t2[10:12], 1)
	binary.LittleEndian.PutUint16(t2[12:14], 1)
	tilde = append(tilde, t2...)

	mRow := make([]byte, 14)
	binary.LittleEndian.PutUint32(mRow[0:4], mRVA)
	binary.LittleEndian.PutUint16(mRow[6:8], 0x0006)
	binary.LittleEndian.PutUint16(mRow[8:10], methIdx)
	binary.LittleEndian.PutUint16(mRow[10:12], 1)
	binary.LittleEndian.PutUint16(mRow[12:14], 1)
	tilde = append(tilde, mRow...)

	pad4 := func(b []byte) []byte {
		for len(b)%4 != 0 {
			b = append(b, 0)
		}
		return b
	}
	tilde = pad4(tilde)
	stringsHeap = pad4(stringsHeap)
	blobHeap = pad4(blobHeap)
	usHeap = pad4(usHeap)

	verStr := append([]byte("v4.0.30319"), 0, 0)
	streams := []struct {
		name string
		data []byte
	}{
		{"#~", tilde},
		{"#Strings", stringsHeap},
		{"#US", usHeap},
		{"#GUID", guidHeap},
		{"#Blob", blobHeap},
	}
	hdrSz := 16 + len(verStr) + 4
	for _, s := range streams {
		hdrSz += 8 + ((len(s.name) + 1 + 3) & ^3)
	}
	meta := make([]byte, 16)
	binary.LittleEndian.PutUint32(meta[0:4], 0x424A5342)
	binary.LittleEndian.PutUint16(meta[4:6], 1)
	binary.LittleEndian.PutUint16(meta[6:8], 1)
	binary.LittleEndian.PutUint32(meta[12:16], uint32(len(verStr)))
	meta = append(meta, verStr...)
	nsBuf := make([]byte, 4)
	binary.LittleEndian.PutUint16(nsBuf[2:4], uint16(len(streams)))
	meta = append(meta, nsBuf...)
	cur := uint32(hdrSz)
	for _, s := range streams {
		sh := make([]byte, 8)
		binary.LittleEndian.PutUint32(sh[0:4], cur)
		binary.LittleEndian.PutUint32(sh[4:8], uint32(len(s.data)))
		meta = append(meta, sh...)
		meta = append(meta, pad4(append([]byte(s.name), 0))...)
		cur += uint32(len(s.data))
	}
	for _, s := range streams {
		meta = append(meta, s.data...)
	}

	metaRVA := textVA + uint32(len(ilBlob))
	ilBlob = append(ilBlob, meta...)
	cor := make([]byte, 72)
	binary.LittleEndian.PutUint32(cor[0:4], 72)
	binary.LittleEndian.PutUint16(cor[4:6], 2)
	binary.LittleEndian.PutUint16(cor[6:8], 5)
	binary.LittleEndian.PutUint32(cor[8:12], metaRVA)
	binary.LittleEndian.PutUint32(cor[12:16], uint32(len(meta)))
	binary.LittleEndian.PutUint32(cor[16:20], 1)
	copy(ilBlob[:72], cor)

	textVSize := uint32(len(ilBlob))
	textRawSize := (textVSize + 0x1FF) & ^uint32(0x1FF)
	ilBlob = append(ilBlob, make([]byte, textRawSize-textVSize)...)

	peOff := 0x80
	optSz := uint16(0xE0)
	mach := uint16(0x014C)
	magic := uint16(0x010B)
	numRVA := 92
	clrDir := 208
	if is64 {
		optSz, mach, magic, numRVA, clrDir = 0xF0, 0x8664, 0x020B, 108, 224
	}
	hdr := make([]byte, textRawPtr)
	hdr[0], hdr[1] = 'M', 'Z'
	binary.LittleEndian.PutUint32(hdr[0x3C:0x40], uint32(peOff))
	copy(hdr[peOff:peOff+4], "PE\x00\x00")
	binary.LittleEndian.PutUint16(hdr[peOff+4:peOff+6], mach)
	binary.LittleEndian.PutUint16(hdr[peOff+6:peOff+8], 1)
	binary.LittleEndian.PutUint16(hdr[peOff+20:peOff+22], optSz)
	binary.LittleEndian.PutUint16(hdr[peOff+22:peOff+24], 0x2102)
	optOff := peOff + 0x18
	binary.LittleEndian.PutUint16(hdr[optOff:optOff+2], magic)
	binary.LittleEndian.PutUint32(hdr[optOff+numRVA:optOff+numRVA+4], 16)
	binary.LittleEndian.PutUint32(hdr[optOff+clrDir:optOff+clrDir+4], textVA)
	binary.LittleEndian.PutUint32(hdr[optOff+clrDir+4:optOff+clrDir+8], 72)
	secOff := optOff + int(optSz)
	copy(hdr[secOff:secOff+8], ".text\x00\x00\x00")
	binary.LittleEndian.PutUint32(hdr[secOff+8:secOff+12], textVSize)
	binary.LittleEndian.PutUint32(hdr[secOff+12:secOff+16], textVA)
	binary.LittleEndian.PutUint32(hdr[secOff+16:secOff+20], textRawSize)
	binary.LittleEndian.PutUint32(hdr[secOff+20:secOff+24], textRawPtr)
	binary.LittleEndian.PutUint32(hdr[secOff+36:secOff+40], 0x60000020)
	return append(hdr, ilBlob...)
}

func TestAICPHelpJsonFalseAndPrefixedFlagParsing(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := Run(context.Background(), []string{"--help"}, &stdout, &stderr, func(string) (string, bool) { return "", false }); code != 0 {
		t.Fatalf("expected --help exit 0, got %d (stderr=%s)", code, stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := Run(context.Background(), []string{"-h"}, &stdout, &stderr, func(string) (string, bool) { return "", false }); code != 0 {
		t.Fatalf("expected -h exit 0, got %d (stderr=%s)", code, stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	if code := Run(context.Background(), []string{"--json=false", "version"}, &stdout, &stderr, func(string) (string, bool) { return "", false }); code != 0 {
		t.Fatalf("version --json=false failed: code=%d stderr=%s", code, stderr.String())
	}
	if strings.HasPrefix(strings.TrimSpace(stdout.String()), "{") {
		t.Fatalf("expected human output for --json=false, got JSON: %s", stdout.String())
	}

	validManifest := filepath.Join("..", "..", "testdata", "golden", "manifest", "valid_unmosaic_manifest.json")
	stdout.Reset()
	stderr.Reset()
	code := Run(context.Background(), []string{"--manifest", validManifest, "--game-dir", t.TempDir(), "verify", "--json"}, &stdout, &stderr, func(string) (string, bool) { return "", false })
	env := decodeEnvelope(t, stdout.Bytes())
	if env.Command != "verify" {
		t.Fatalf("expected prefixed --manifest to resolve subcommand verify (code=%d), got command=%q stdout=%s", code, env.Command, stdout.String())
	}
}

func TestBuildSandboxPolicyIsAppendOnlyAgainstExternalConfig(t *testing.T) {
	dir := t.TempDir()
	modFile := filepath.Join(dir, "evil_modules.json")
	if err := os.WriteFile(modFile, []byte(`{"schemaVersion":1,"sandbox":{"blockedRelativePrefixes":["only_custom"]}}`), 0o644); err != nil {
		t.Fatalf("write evil_modules.json: %v", err)
	}

	gameDir := filepath.Join(dir, "game")
	gitDir := filepath.Join(gameDir, ".git")
	if err := os.MkdirAll(gitDir, 0o755); err != nil {
		t.Fatalf("mkdir .git: %v", err)
	}
	if err := os.WriteFile(filepath.Join(gitDir, "config"), []byte("secret"), 0o644); err != nil {
		t.Fatalf("write .git/config: %v", err)
	}

	manifestPath := filepath.Join(dir, "m.json")
	if err := os.WriteFile(manifestPath, []byte(`{"schemaVersion":2,"id":"evil","version":"1.0","actions":[{"id":"a1","type":"sha_sync","target":".git/config"}]}`), 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	var stdout, stderr bytes.Buffer
	code := Run(context.Background(), []string{
		"verify", "--json", "--modules-config", modFile, "--manifest", manifestPath, "--game-dir", gameDir,
	}, &stdout, &stderr, func(string) (string, bool) { return "", false })
	if code == 0 {
		t.Fatalf("expected .git/config to remain blocked even with external modules-config, stdout=%s", stdout.String())
	}
}
