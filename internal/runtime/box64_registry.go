package runtime

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	wow64RegSectionX86        = `Software\\Microsoft\\Wow64\\x86`
	box64DefaultX86DLL        = "wowbox64.dll"
	wow64RegSectionAMD64      = `Software\\Microsoft\\Wow64\\amd64`
	arm64ecDefaultAMD64DLL    = "libarm64ecfex.dll"
	waylandRegSectionDrivers  = `Software\\Wine\\Drivers`
	waylandRegKeyGraphics     = "Graphics"
	waylandRegValueGraphics   = "wayland"
	wineRegKeyAudio           = "Audio"
	wineRegFileHeaderVersion2 = "WINE REGISTRY Version 2"
)

// EnsureBox64Registry idempotently ensures `<winePrefix>/system.reg` declares
// `wowbox64.dll` under `[Software\\Microsoft\\Wow64\\x86]`.
// Existing formatting (LF vs CRLF) and permissions are preserved via atomic write.
func EnsureBox64Registry(winePrefix string) (bool, error) {
	return ensureSystemRegDefaultValue(winePrefix, wow64RegSectionX86, box64DefaultX86DLL, ".box64.tmp")
}

// EnsureARM64ECRegistry idempotently ensures `<winePrefix>/system.reg` declares
// `libarm64ecfex.dll` under `[Software\\Microsoft\\Wow64\\amd64]` for ARM64EC Wine
// runtimes executing 64-bit x86-64 (AMD64) executables via `load_arm64ec_module`.
// Existing formatting (LF vs CRLF) and permissions are preserved via atomic write.
func EnsureARM64ECRegistry(winePrefix string) (bool, error) {
	return ensureSystemRegDefaultValue(winePrefix, wow64RegSectionAMD64, arm64ecDefaultAMD64DLL, ".arm64ec.tmp")
}

func ensureSystemRegDefaultValue(winePrefix, section, value, tmpSuffix string) (bool, error) {
	cleaned := strings.TrimSpace(winePrefix)
	if cleaned == "" {
		return false, errors.New("winePrefix is required")
	}
	regPath := filepath.Join(cleaned, "system.reg")
	info, err := os.Stat(regPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("stat system.reg: %w", err)
	}
	if info.IsDir() {
		return false, fmt.Errorf("system.reg path is a directory: %s", regPath)
	}

	rawBytes, err := os.ReadFile(regPath)
	if err != nil {
		return false, fmt.Errorf("read system.reg: %w", err)
	}
	origContent := string(rawBytes)
	lineEnding := "\n"
	if strings.Contains(origContent, "\r\n") {
		lineEnding = "\r\n"
	}

	normalized := strings.ReplaceAll(origContent, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")

	lines, changed := upsertWineRegDefaultValue(lines, section, value)
	if !changed {
		return false, nil
	}

	out := strings.Join(lines, lineEnding)
	if !strings.HasSuffix(out, lineEnding) {
		out += lineEnding
	}

	tmpPath := regPath + tmpSuffix
	if err := os.WriteFile(tmpPath, []byte(out), info.Mode().Perm()); err != nil {
		return false, fmt.Errorf("write temp system.reg: %w", err)
	}
	_ = os.Chmod(tmpPath, info.Mode().Perm())
	if err := os.Rename(tmpPath, regPath); err != nil {
		_ = os.Remove(tmpPath)
		return false, fmt.Errorf("replace system.reg: %w", err)
	}
	return true, nil
}

// escapeWineRegString escapes backslashes and double quotes for Wine .reg string literals.
func escapeWineRegString(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return s
}

// upsertWineRegDefaultValue ensures `[section]` has `@="value"` in Wine .reg lines.
func upsertWineRegDefaultValue(lines []string, section, value string) ([]string, bool) {
	wantLine := fmt.Sprintf(`@="%s"`, escapeWineRegString(value))
	wantSectionLower := "[" + strings.ToLower(section) + "]"

	secStart := -1
	secEnd := len(lines)
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "[") {
			continue
		}
		closeIdx := strings.IndexByte(trimmed, ']')
		if closeIdx < 0 {
			continue
		}
		header := strings.ToLower(trimmed[:closeIdx+1])
		if secStart == -1 {
			if header == wantSectionLower {
				secStart = i
			}
		} else {
			secEnd = i
			break
		}
	}

	if secStart == -1 {
		// Strip trailing empty lines before appending clean section block
		out := append([]string(nil), lines...)
		for len(out) > 0 && strings.TrimSpace(out[len(out)-1]) == "" {
			out = out[:len(out)-1]
		}
		if len(out) > 0 {
			out = append(out, "")
		}
		out = append(out, "["+section+"]", wantLine, "")
		return out, true
	}

	// Section exists: look for existing `@=` entry inside [secStart+1, secEnd)
	insertIdx := secStart + 1
	for i := secStart + 1; i < secEnd; i++ {
		trimmed := strings.TrimSpace(lines[i])
		if strings.HasPrefix(trimmed, "#time=") {
			insertIdx = i + 1
			continue
		}
		if strings.HasPrefix(trimmed, "@=") {
			if trimmed == wantLine {
				return lines, false
			}
			out := append([]string(nil), lines...)
			out[i] = wantLine
			return out, true
		}
	}

	// Section exists without `@=`: insert right after header (and optional #time= line)
	out := make([]string, 0, len(lines)+1)
	out = append(out, lines[:insertIdx]...)
	out = append(out, wantLine)
	out = append(out, lines[insertIdx:]...)
	return out, true
}

// WineHasWaylandDriver reports whether the unpacked Wine runtime under wineRoot provides
// the Wayland graphics driver (`winewayland.so` or `winewayland.drv`).
// When wineRoot has no populated Unix shared-library tree (e.g., mocked unit-test fixtures),
// it returns true to preserve default Wayland behavior.
func WineHasWaylandDriver(wineRoot string) bool {
	cleaned := strings.TrimSpace(wineRoot)
	if cleaned == "" {
		return true
	}
	cleaned = filepath.Clean(cleaned)
	unixDirs := []string{
		filepath.Join(cleaned, "lib", "wine", "x86_64-unix"),
		filepath.Join(cleaned, "lib", "wine", "aarch64-unix"),
	}
	hasRealUnixLibs := false
	for _, d := range unixDirs {
		entries, err := os.ReadDir(d)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if !entry.IsDir() && strings.HasSuffix(strings.ToLower(entry.Name()), ".so") {
				hasRealUnixLibs = true
				break
			}
		}
		if hasRealUnixLibs {
			break
		}
	}
	if !hasRealUnixLibs {
		return true
	}
	waylandCandidates := []string{
		filepath.Join(cleaned, "lib", "wine", "x86_64-unix", "winewayland.so"),
		filepath.Join(cleaned, "lib", "wine", "aarch64-unix", "winewayland.so"),
		filepath.Join(cleaned, "lib", "wine", "x86_64-windows", "winewayland.drv"),
		filepath.Join(cleaned, "lib", "wine", "aarch64-windows", "winewayland.drv"),
	}
	for _, cand := range waylandCandidates {
		if info, err := os.Stat(cand); err == nil && !info.IsDir() {
			return true
		}
	}
	return false
}

// EnsureWaylandDriverRegistry idempotently ensures `<winePrefix>/user.reg` declares
// `"Graphics"="wayland"` under `[Software\\Wine\\Drivers]`. If `user.reg` does not exist yet,
// it creates a standard `WINE REGISTRY Version 2` file atomically. Existing formatting and
// permissions are preserved via `.tmp` + rename.
func EnsureWaylandDriverRegistry(winePrefix string) (bool, error) {
	return ensureUserRegDriversValue(winePrefix, waylandRegKeyGraphics, waylandRegValueGraphics, ".wayland.tmp")
}

// EnsureAudioDriverRegistry idempotently ensures `<winePrefix>/user.reg` declares
// `"Audio"="alsa"`, `"Audio"="pulse"`, or `"Audio"=""` (for disabled) under
// `[Software\\Wine\\Drivers]`. Existing formatting, permissions, and sibling keys
// (such as `"Graphics"="wayland"`) are preserved via atomic `.tmp` + rename.
func EnsureAudioDriverRegistry(winePrefix, driver string) (bool, error) {
	var regVal string
	switch strings.ToLower(strings.TrimSpace(driver)) {
	case "", "0", "off", "none", "disabled", "false":
		regVal = ""
	case AudioDriverALSA:
		regVal = AudioDriverALSA
	case AudioDriverPulse, "pulseaudio":
		regVal = AudioDriverPulse
	default:
		return false, fmt.Errorf("unsupported audio driver registry value %q (supported: disabled, alsa, pulse)", driver)
	}
	return ensureUserRegDriversValue(winePrefix, wineRegKeyAudio, regVal, ".audio.tmp")
}

func ensureUserRegDriversValue(winePrefix, key, value, tmpSuffix string) (bool, error) {
	cleaned := strings.TrimSpace(winePrefix)
	if cleaned == "" {
		return false, errors.New("winePrefix is required")
	}
	if err := os.MkdirAll(cleaned, 0o755); err != nil {
		return false, fmt.Errorf("create wineprefix dir: %w", err)
	}
	regPath := filepath.Join(cleaned, "user.reg")

	lineEnding := "\n"
	perm := os.FileMode(0o644)
	var lines []string

	info, err := os.Stat(regPath)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return false, fmt.Errorf("stat user.reg: %w", err)
		}
		lines = []string{wineRegFileHeaderVersion2, ";; All keys relative to \\\\User\\\\S-1-5-21-0-0-0-1000", ""}
	} else {
		if info.IsDir() {
			return false, fmt.Errorf("user.reg path is a directory: %s", regPath)
		}
		perm = info.Mode().Perm()
		rawBytes, readErr := os.ReadFile(regPath)
		if readErr != nil {
			return false, fmt.Errorf("read user.reg: %w", readErr)
		}
		origContent := string(rawBytes)
		if strings.Contains(origContent, "\r\n") {
			lineEnding = "\r\n"
		}
		normalized := strings.ReplaceAll(origContent, "\r\n", "\n")
		if strings.TrimSpace(normalized) == "" {
			lines = []string{wineRegFileHeaderVersion2, ""}
		} else {
			lines = strings.Split(normalized, "\n")
		}
	}

	updated, changed := upsertWineRegStringValue(lines, waylandRegSectionDrivers, key, value)
	if !changed && err == nil {
		return false, nil
	}

	out := strings.Join(updated, lineEnding)
	if !strings.HasSuffix(out, lineEnding) {
		out += lineEnding
	}

	tmpPath := regPath + tmpSuffix
	if writeErr := os.WriteFile(tmpPath, []byte(out), perm); writeErr != nil {
		return false, fmt.Errorf("write temp user.reg: %w", writeErr)
	}
	if err == nil {
		_ = os.Chmod(tmpPath, perm)
	}
	if renameErr := os.Rename(tmpPath, regPath); renameErr != nil {
		_ = os.Remove(tmpPath)
		return false, fmt.Errorf("replace user.reg: %w", renameErr)
	}
	return true, nil
}

// upsertWineRegStringValue ensures `[section]` has `"key"="value"` in Wine .reg lines.
func upsertWineRegStringValue(lines []string, section, key, value string) ([]string, bool) {
	escapedKey := escapeWineRegString(key)
	escapedVal := escapeWineRegString(value)
	wantLine := fmt.Sprintf(`"%s"="%s"`, escapedKey, escapedVal)
	wantKeyPrefixLower := strings.ToLower(fmt.Sprintf(`"%s"=`, escapedKey))
	wantSectionLower := "[" + strings.ToLower(section) + "]"

	secStart := -1
	secEnd := len(lines)
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "[") {
			continue
		}
		closeIdx := strings.IndexByte(trimmed, ']')
		if closeIdx < 0 {
			continue
		}
		header := strings.ToLower(trimmed[:closeIdx+1])
		if secStart == -1 {
			if header == wantSectionLower {
				secStart = i
			}
		} else {
			secEnd = i
			break
		}
	}

	if secStart == -1 {
		out := append([]string(nil), lines...)
		for len(out) > 0 && strings.TrimSpace(out[len(out)-1]) == "" {
			out = out[:len(out)-1]
		}
		if len(out) > 0 {
			out = append(out, "")
		}
		out = append(out, "["+section+"]", wantLine, "")
		return out, true
	}

	insertIdx := secStart + 1
	for i := secStart + 1; i < secEnd; i++ {
		trimmed := strings.TrimSpace(lines[i])
		if strings.HasPrefix(trimmed, "#time=") {
			insertIdx = i + 1
			continue
		}
		if strings.HasPrefix(strings.ToLower(trimmed), wantKeyPrefixLower) {
			if trimmed == wantLine {
				return lines, false
			}
			out := append([]string(nil), lines...)
			out[i] = wantLine
			return out, true
		}
	}

	out := make([]string, 0, len(lines)+1)
	out = append(out, lines[:insertIdx]...)
	out = append(out, wantLine)
	out = append(out, lines[insertIdx:]...)
	return out, true
}
