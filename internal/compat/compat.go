// Package compat provides game version compatibility matching and SHA-256 verification
// aligned with AICL compatibleGameVersions and sha256 verification rules.
package compat

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/hazure/aicp/internal/perf"
)

// Verifier defines an extensible integrity verification contract.
type Verifier interface {
	ID() string
	VerifyFile(ctx context.Context, path string, expectedDigest string) error
	ComputeFile(ctx context.Context, path string) (string, error)
}

// SHA256Verifier verifies files against expected hex-encoded SHA-256 digests.
type SHA256Verifier struct{}

// ID returns the capability identifier for SHA-256 verification.
func (SHA256Verifier) ID() string {
	return "verifier.sha256"
}

// ComputeFile streams the target file and returns its lowercase hex SHA-256 digest.
func (SHA256Verifier) ComputeFile(ctx context.Context, path string) (digest string, err error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open %q for sha256: %w", path, err)
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("close %q after sha256: %w", path, closeErr)
		}
	}()

	h := sha256.New()
	pool := perf.DefaultPool()
	bufPtr := pool.Acquire()
	defer pool.Release(bufPtr)
	buf := *bufPtr
	for {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", ctxErr
		}
		n, readErr := f.Read(buf)
		if n > 0 {
			if _, wErr := h.Write(buf[:n]); wErr != nil {
				return "", fmt.Errorf("hash buffer: %w", wErr)
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return "", fmt.Errorf("read %q: %w", path, readErr)
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// VerifyFile compares the file's SHA-256 against expectedDigest (case-insensitive hex).
func (v SHA256Verifier) VerifyFile(ctx context.Context, path string, expectedDigest string) error {
	expected := strings.ToLower(strings.TrimSpace(expectedDigest))
	if expected == "" {
		return fmt.Errorf("expected sha256 digest is empty")
	}
	actual, err := v.ComputeFile(ctx, path)
	if err != nil {
		return err
	}
	if actual != expected {
		return fmt.Errorf("sha256 mismatch for %q: expected %s, got %s", path, expected, actual)
	}
	return nil
}

var (
	verPrefixRe  = regexp.MustCompile(`(?i)^(?:ver|v)([0-9])`)
	compactVerRe = regexp.MustCompile(`^0([0-9]{2,}[A-Za-z0-9]*)$`)
	tokenPartsRe = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)*)([A-Za-z]*)$`)
)

// NormalizeVersion aligns version tokens (e.g., "ver0.30i", "030i" -> "0.30i").
func NormalizeVersion(raw string) string {
	token := strings.TrimSpace(raw)
	if token == "" {
		return ""
	}
	token = verPrefixRe.ReplaceAllString(token, "$1")
	if m := compactVerRe.FindStringSubmatch(token); m != nil {
		token = "0." + m[1]
	}
	return strings.ToLower(token)
}

// MatchGameVersion evaluates whether gameVersion satisfies at least one compatibleGameVersions rule.
// Supported rules: "*", exact ("0.30i"), wildcard suffix ("0.30*"), and comparators (>=, <=, >, <).
func MatchGameVersion(gameVersion string, rules []string) (bool, error) {
	normGame := NormalizeVersion(gameVersion)
	if normGame == "" {
		return false, fmt.Errorf("game version is empty")
	}
	if len(rules) == 0 {
		return false, nil
	}

	for _, rawRule := range rules {
		rule := strings.TrimSpace(rawRule)
		if rule == "" {
			continue
		}
		if rule == "*" {
			return true, nil
		}

		matched, err := evalRule(normGame, rule)
		if err != nil {
			return false, err
		}
		if matched {
			return true, nil
		}
	}
	return false, nil
}

func evalRule(normGame, rule string) (bool, error) {
	for _, op := range []string{">=", "<=", ">", "<", "="} {
		if strings.HasPrefix(rule, op) {
			rhs := NormalizeVersion(strings.TrimPrefix(rule, op))
			if rhs == "" {
				return false, fmt.Errorf("invalid comparator rule %q", rule)
			}
			cmp, err := CompareVersions(normGame, rhs)
			if err != nil {
				return false, err
			}
			switch op {
			case ">=":
				return cmp >= 0, nil
			case "<=":
				return cmp <= 0, nil
			case ">":
				return cmp > 0, nil
			case "<":
				return cmp < 0, nil
			case "=":
				return cmp == 0, nil
			}
		}
	}

	if strings.HasSuffix(rule, "*") {
		prefix := NormalizeVersion(strings.TrimSuffix(rule, "*"))
		return strings.HasPrefix(normGame, prefix), nil
	}

	return normGame == NormalizeVersion(rule), nil
}

// CompareVersions compares two game version tokens (numeric segments + optional letter suffix).
func CompareVersions(a, b string) (int, error) {
	na := NormalizeVersion(a)
	nb := NormalizeVersion(b)
	ma := tokenPartsRe.FindStringSubmatch(na)
	mb := tokenPartsRe.FindStringSubmatch(nb)
	if ma == nil || mb == nil {
		return strings.Compare(na, nb), nil
	}

	numsA := strings.Split(ma[1], ".")
	numsB := strings.Split(mb[1], ".")
	maxLen := len(numsA)
	if len(numsB) > maxLen {
		maxLen = len(numsB)
	}
	for i := 0; i < maxLen; i++ {
		var va, vb int
		if i < len(numsA) {
			parsed, err := strconv.Atoi(numsA[i])
			if err != nil {
				return 0, fmt.Errorf("parse version %q: %w", a, err)
			}
			va = parsed
		}
		if i < len(numsB) {
			parsed, err := strconv.Atoi(numsB[i])
			if err != nil {
				return 0, fmt.Errorf("parse version %q: %w", b, err)
			}
			vb = parsed
		}
		if va < vb {
			return -1, nil
		}
		if va > vb {
			return 1, nil
		}
	}
	return strings.Compare(ma[2], mb[2]), nil
}
