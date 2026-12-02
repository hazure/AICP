package storage

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

var (
	// ErrSandboxTraversal indicates a path traversal, drive injection, or root-escape attempt.
	ErrSandboxTraversal = errors.New("sandbox path traversal blocked")
	// ErrSandboxSymlinkEscape indicates a symlink resolves outside the authorized game root.
	ErrSandboxSymlinkEscape = errors.New("sandbox symlink escape blocked")
	// ErrSandboxProtectedPath indicates an attempt to target a protected OS/system path.
	ErrSandboxProtectedPath = errors.New("sandbox protected system path blocked")
)

// SandboxPolicy defines soft-coded path protection rules enforced before file verification or writes.
type SandboxPolicy struct {
	BlockedRelativePrefixes []string `json:"blockedRelativePrefixes"`
	BlockedHostPrefixes     []string `json:"blockedHostPrefixes"`
	AllowSymlinksWithinRoot bool     `json:"allowSymlinksWithinRoot"`
}

// DefaultSandboxPolicy returns the standard soft-coded protection policy covering
// Windows/System32, POSIX system directories, and internal VCS/metadata directories.
func DefaultSandboxPolicy() SandboxPolicy {
	return SandboxPolicy{
		BlockedRelativePrefixes: []string{
			"windows",
			"system32",
			"syswow64",
			"etc",
			"system",
			"usr",
			"bin",
			"sbin",
			"boot",
			"dev",
			"proc",
			"sys",
			".git",
			".aicp",
			"bepinex",
		},
		BlockedHostPrefixes: []string{
			"/etc",
			"/system",
			"/usr",
			"/bin",
			"/sbin",
			"/boot",
			"/dev",
			"/proc",
			"/sys",
		},
		AllowSymlinksWithinRoot: true,
	}
}

// Sandbox enforces path traversal, symlink-escape, and protected-path checks against an authorized root.
type Sandbox struct {
	resolver *PathResolver
	policy   SandboxPolicy
}

// NewSandbox constructs a Sandbox backed by resolver and policy.
func NewSandbox(resolver *PathResolver, policy SandboxPolicy) *Sandbox {
	if resolver == nil {
		resolver = NewPathResolver(ResolverConfig{})
	}
	if len(policy.BlockedRelativePrefixes) == 0 && len(policy.BlockedHostPrefixes) == 0 {
		policy = DefaultSandboxPolicy()
	}
	return &Sandbox{
		resolver: resolver,
		policy:   policy,
	}
}

// Policy returns the active SandboxPolicy snapshot.
func (s *Sandbox) Policy() SandboxPolicy {
	return s.policy
}

// ValidateTargetPath validates rel strictly within gameRoot against traversal,
// symlink escape, and protected system paths.
func (s *Sandbox) ValidateTargetPath(gameRoot, rel string) (resolvedHost string, safeRel string, err error) {
	if s == nil {
		return "", "", fmt.Errorf("sandbox is nil")
	}
	if strings.TrimSpace(gameRoot) == "" {
		return "", "", fmt.Errorf("%w: game root is empty", ErrSandboxTraversal)
	}

	safeRel, err = ValidateRelativePath(rel)
	if err != nil {
		return "", "", fmt.Errorf("%w: %v", ErrSandboxTraversal, err)
	}
	if err := s.checkProtectedRelative(safeRel); err != nil {
		return "", "", err
	}

	hostRoot, err := s.resolver.ResolveHostPath(gameRoot)
	if err != nil {
		return "", "", fmt.Errorf("%w: %v", ErrSandboxTraversal, err)
	}
	absRoot, err := filepath.Abs(hostRoot)
	if err != nil {
		return "", "", fmt.Errorf("abs game root %q: %w", hostRoot, err)
	}
	realRoot, err := evalSymlinksWithAncestor(absRoot)
	if err != nil {
		return "", "", fmt.Errorf("resolve real game root %q: %w", absRoot, err)
	}

	resolvedHost, _, err = s.resolver.ResolveTargetPath(absRoot, safeRel)
	if err != nil {
		return "", "", fmt.Errorf("%w: %v", ErrSandboxTraversal, err)
	}
	absTarget, err := filepath.Abs(resolvedHost)
	if err != nil {
		return "", "", fmt.Errorf("abs target %q: %w", resolvedHost, err)
	}

	if !s.policy.AllowSymlinksWithinRoot {
		if symErr := rejectAnySymlinkComponent(absRoot, absTarget); symErr != nil {
			return "", "", symErr
		}
	}

	realTarget, err := evalSymlinksWithAncestor(absTarget)
	if err != nil {
		return "", "", fmt.Errorf("resolve real target %q: %w", absTarget, err)
	}
	if err := ensureContained(realRoot, realTarget); err != nil {
		return "", "", fmt.Errorf("%w: %v", ErrSandboxSymlinkEscape, err)
	}
	if err := s.checkProtectedHost(realTarget); err != nil {
		return "", "", err
	}
	return resolvedHost, safeRel, nil
}

func (s *Sandbox) checkProtectedRelative(safeRel string) error {
	norm := strings.ToLower(strings.Trim(strings.ReplaceAll(safeRel, `\`, "/"), "/"))
	segments := strings.Split(norm, "/")

	for _, rawPrefix := range s.policy.BlockedRelativePrefixes {
		prefix := strings.ToLower(strings.Trim(strings.ReplaceAll(strings.TrimSpace(rawPrefix), `\`, "/"), "/"))
		if prefix == "" {
			continue
		}
		if norm == prefix || strings.HasPrefix(norm, prefix+"/") {
			return fmt.Errorf("%w: relative path %q matches blocked prefix %q", ErrSandboxProtectedPath, safeRel, rawPrefix)
		}
		if strings.Contains(prefix, "/") {
			if strings.Contains("/"+norm+"/", "/"+prefix+"/") {
				return fmt.Errorf("%w: relative path %q contains protected sub-path %q", ErrSandboxProtectedPath, safeRel, rawPrefix)
			}
		} else {
			for _, seg := range segments {
				if seg == prefix {
					return fmt.Errorf("%w: relative path %q contains protected segment %q", ErrSandboxProtectedPath, safeRel, rawPrefix)
				}
			}
		}
	}
	for _, seg := range segments {
		if seg == "system32" || seg == "syswow64" {
			return fmt.Errorf("%w: relative path %q targets protected Windows system directory %q", ErrSandboxProtectedPath, safeRel, seg)
		}
	}
	return nil
}

func (s *Sandbox) checkProtectedHost(realTarget string) error {
	norm := strings.ToLower(filepath.ToSlash(filepath.Clean(realTarget)))
	for _, rawRoot := range s.policy.BlockedHostPrefixes {
		cleanPrefix := strings.ToLower(strings.TrimRight(filepath.ToSlash(strings.TrimSpace(rawRoot)), "/"))
		if cleanPrefix == "" {
			continue
		}
		if norm == cleanPrefix || strings.HasPrefix(norm, cleanPrefix+"/") {
			return fmt.Errorf("%w: resolved path %q targets protected host prefix %q", ErrSandboxProtectedPath, realTarget, rawRoot)
		}
	}
	if strings.Contains(norm, "/windows/system32/") || strings.HasSuffix(norm, "/windows/system32") ||
		strings.Contains(norm, "/windows/syswow64/") || strings.HasSuffix(norm, "/windows/syswow64") {
		return fmt.Errorf("%w: resolved path %q targets Windows system directory", ErrSandboxProtectedPath, realTarget)
	}
	return nil
}

func rejectAnySymlinkComponent(root, target string) error {
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(target))
	if err != nil {
		return fmt.Errorf("%w: %v", ErrSandboxTraversal, err)
	}
	if rel == "." {
		return nil
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	cur := filepath.Clean(root)
	for _, part := range parts {
		cur = filepath.Join(cur, part)
		info, lErr := os.Lstat(cur)
		if lErr != nil {
			if errors.Is(lErr, os.ErrNotExist) {
				break
			}
			return fmt.Errorf("lstat %q: %w", cur, lErr)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: symlink disallowed at %q", ErrSandboxSymlinkEscape, cur)
		}
	}
	return nil
}

func evalSymlinksWithAncestor(path string) (string, error) {
	clean := filepath.Clean(path)
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		return filepath.Clean(resolved), nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}

	var missing []string
	cur := clean
	for {
		parent := filepath.Dir(cur)
		missing = append(missing, filepath.Base(cur))
		if parent == cur {
			return clean, nil
		}
		if resolved, err := filepath.EvalSymlinks(parent); err == nil {
			out := resolved
			for i := len(missing) - 1; i >= 0; i-- {
				out = filepath.Join(out, missing[i])
			}
			return filepath.Clean(out), nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		cur = parent
	}
}
