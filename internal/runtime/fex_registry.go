package runtime

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	fexRegSectionAMD64 = `Software\\Microsoft\\Wow64\\amd64`
	fexRegSectionX86   = `Software\\Microsoft\\Wow64\\x86`
	fexDefaultAMD64DLL = "libarm64ecfex.dll"
	fexDefaultX86DLL   = "libwow64fex.dll"
)

// EnsureFEXRegistry idempotently ensures `<winePrefix>/system.reg` declares the
// ARM64EC (`amd64`) and WoW64 (`x86`) FEX emulator DLL defaults under
// `[Software\\Microsoft\\Wow64\\amd64]` and `[Software\\Microsoft\\Wow64\\x86]`.
// Existing file formatting (LF vs CRLF) and permissions are preserved via atomic write.
func EnsureFEXRegistry(winePrefix string) (bool, error) {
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

	var changed1, changed2 bool
	lines, changed1 = upsertWineRegDefaultValue(lines, fexRegSectionAMD64, fexDefaultAMD64DLL)
	lines, changed2 = upsertWineRegDefaultValue(lines, fexRegSectionX86, fexDefaultX86DLL)
	if !changed1 && !changed2 {
		return false, nil
	}

	out := strings.Join(lines, lineEnding)
	if !strings.HasSuffix(out, lineEnding) {
		out += lineEnding
	}

	tmpPath := regPath + ".fex.tmp"
	if err := os.WriteFile(tmpPath, []byte(out), info.Mode().Perm()); err != nil {
		return false, fmt.Errorf("write temp system.reg: %w", err)
	}
	if err := os.Rename(tmpPath, regPath); err != nil {
		_ = os.Remove(tmpPath)
		return false, fmt.Errorf("replace system.reg: %w", err)
	}
	return true, nil
}

// upsertWineRegDefaultValue ensures `[section]` has `@="value"` in Wine .reg lines.
func upsertWineRegDefaultValue(lines []string, section, value string) ([]string, bool) {
	wantLine := fmt.Sprintf(`@="%s"`, value)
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
