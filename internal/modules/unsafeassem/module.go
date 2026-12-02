// Package unsafeassem implements the decoupled il_binary_patch module for XX.IN::Awake anti-VM patching.
package unsafeassem

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/hazure/aicp/internal/config"
	"github.com/hazure/aicp/internal/patcher"
	"github.com/hazure/aicp/internal/pecli"
	"github.com/hazure/aicp/internal/perf"
	"github.com/hazure/aicp/internal/storage"
)

const (
	DefaultModuleID         = "patch-unsafe-assem"
	ActionType              = "il_binary_patch"
	DefaultSceneErrorString = "SceneCannotLaunch_InvalidEnviroment"
	DefaultUnsafeAssemToken = uint32(0x7000E3FE)
	unsafeAssemBlockLen     = 25
)

var (
	unsafeAssemPrefix     = []byte{0x06, 0x2D, 0x16}
	unsafeAssemTail       = []byte{0x28, 0x65, 0x0A, 0x00, 0x0A, 0x02, 0x28, 0x89, 0x00, 0x00, 0x0A, 0x28, 0xAF, 0x01, 0x00, 0x0A, 0x2A}
	unsafeAssemPatchBytes = func() []byte {
		b := make([]byte, unsafeAssemBlockLen)
		b[0] = 0x2B // br.s
		b[1] = 0x17 // +23
		return b
	}()
)

// ScanResult captures the located XX.IN::Awake anti-VM block or already-patched state.
type ScanResult struct {
	TargetOffset     int64
	MatchedToken     uint32
	ExpectedOrig     []byte
	PatchBytes       []byte
	IsAlreadyPatched bool
}

// Module implements patcher.ActionHandler for il_binary_patch.
type Module struct {
	id           string
	name         string
	description  string
	version      string
	priority     int
	dependencies []string
	source       string
	sceneString  string
	actionTypes  []string
}

// NewModule constructs a decoupled unsafeAssem patch module from config entry settings.
func NewModule(entry config.ModuleEntryConfig) (*Module, error) {
	id := strings.TrimSpace(entry.ID)
	if id == "" {
		id = DefaultModuleID
	}
	name := strings.TrimSpace(entry.Name)
	if name == "" {
		name = "UnsafeAssem Anti-VM Patcher"
	}
	desc := strings.TrimSpace(entry.Description)
	if desc == "" {
		desc = "Atomic 25-byte IL patcher for XX.IN::Awake() anti-VM checks"
	}
	ver := strings.TrimSpace(entry.Version)
	if ver == "" {
		ver = "1.0.0"
	}
	prio := 100
	if entry.Priority != nil {
		prio = *entry.Priority
	}
	src := strings.TrimSpace(entry.Source)
	if src == "" {
		src = "builtin"
	}
	types := entry.ActionTypes
	if len(types) == 0 {
		types = []string{ActionType}
	}
	m := &Module{
		id:           id,
		name:         name,
		description:  desc,
		version:      ver,
		priority:     prio,
		dependencies: append([]string(nil), entry.Dependencies...),
		source:       src,
		sceneString:  DefaultSceneErrorString,
		actionTypes:  append([]string(nil), types...),
	}
	if err := m.Configure(entry.Params); err != nil {
		return nil, err
	}
	return m, nil
}

var _ patcher.ActionHandler = (*Module)(nil)

func (m *Module) ID() string             { return m.id }
func (m *Module) Name() string           { return m.name }
func (m *Module) Description() string    { return m.description }
func (m *Module) CapabilityType() string { return patcher.CapabilityTypeActionHandler }
func (m *Module) Priority() int          { return m.priority }
func (m *Module) Version() string        { return m.version }
func (m *Module) Dependencies() []string { return append([]string(nil), m.dependencies...) }
func (m *Module) Source() string         { return m.source }
func (m *Module) ActionTypes() []string  { return append([]string(nil), m.actionTypes...) }
func (m *Module) IsAvailable(context.Context) (bool, error) {
	return true, nil
}
func (m *Module) OnRegister(context.Context) error   { return nil }
func (m *Module) OnUnregister(context.Context) error { return nil }
func (m *Module) Metadata() map[string]string {
	return map[string]string{
		"actionType":  ActionType,
		"sceneString": m.sceneString,
	}
}

func (m *Module) Configure(params map[string]string) error {
	if s := strings.TrimSpace(params["sceneString"]); s != "" {
		m.sceneString = s
	}
	return nil
}

func (m *Module) resolveSceneString(actCtx patcher.ActionContext) string {
	if s := strings.TrimSpace(actCtx.Action.Params["sceneString"]); s != "" {
		return s
	}
	return m.sceneString
}

func (m *Module) VerifyAction(ctx context.Context, actCtx patcher.ActionContext) (patcher.ActionOutcome, error) {
	if actCtx.ForceSkipSHA {
		return patcher.ActionOutcome{
			StepStatus:     "verified",
			StepDetail:     "force-skip-sha active; target assembly readable",
			FileStatus:     "verified",
			OriginalSHA256: actCtx.CurrentSHA256,
			QueueSHASync:   true,
		}, nil
	}
	scan, err := ScanFile(ctx, actCtx.TargetPath, m.resolveSceneString(actCtx))
	if err != nil {
		return patcher.ActionOutcome{}, err
	}
	status := "verified"
	detail := fmt.Sprintf("located XX.IN::Awake block at 0x%X (token 0x%08X)", scan.TargetOffset, scan.MatchedToken)
	if scan.IsAlreadyPatched {
		status = "already_patched"
		detail = fmt.Sprintf("already patched at 0x%X", scan.TargetOffset)
	}
	return patcher.ActionOutcome{
		StepStatus:     status,
		StepDetail:     detail,
		FileStatus:     status,
		OriginalSHA256: actCtx.CurrentSHA256,
		AlreadyPatched: scan.IsAlreadyPatched,
	}, nil
}

func (m *Module) ApplyAction(ctx context.Context, actCtx patcher.ActionContext) (patcher.ActionOutcome, error) {
	if actCtx.ForceSkipSHA {
		return patcher.ActionOutcome{
			StepStatus:     "skipped_patch",
			StepDetail:     "force-skip-sha active; kept binary unchanged",
			FileStatus:     "unchanged",
			OriginalSHA256: actCtx.CurrentSHA256,
			NewSHA256:      actCtx.CurrentSHA256,
			QueueSHASync:   true,
		}, nil
	}

	scan, err := ScanFile(ctx, actCtx.TargetPath, m.resolveSceneString(actCtx))
	if err != nil {
		return patcher.ActionOutcome{}, err
	}
	if scan.IsAlreadyPatched {
		return patcher.ActionOutcome{
			StepStatus:     "already_patched",
			StepDetail:     fmt.Sprintf("already patched at 0x%X", scan.TargetOffset),
			FileStatus:     "unchanged",
			OriginalSHA256: actCtx.CurrentSHA256,
			NewSHA256:      actCtx.CurrentSHA256,
			AlreadyPatched: true,
			QueueSHASync:   true,
		}, nil
	}

	sidecarSuffix := ""
	if actCtx.Action.RequiresBackup {
		sidecarSuffix = actCtx.SidecarSuffix
		if strings.ContainsAny(sidecarSuffix, "/\\\x00") || strings.Contains(sidecarSuffix, "..") {
			return patcher.ActionOutcome{}, fmt.Errorf("%w: invalid backup suffix %q", patcher.ErrSandboxViolation, sidecarSuffix)
		}
	}
	ticket, err := actCtx.PrepareBackup(actCtx.Action.ID, actCtx.TargetPath, sidecarSuffix)
	if err != nil {
		return patcher.ActionOutcome{}, err
	}

	outcome, err := storage.PatchRegionsAtomic(
		actCtx.TargetPath,
		[]storage.PatchRegion{{
			Offset:      scan.TargetOffset,
			Expected:    scan.ExpectedOrig,
			Replacement: scan.PatchBytes,
		}},
		ticket.SidecarAbsPath,
	)
	if err != nil {
		return patcher.ActionOutcome{}, err
	}

	return patcher.ActionOutcome{
		StepStatus:     "patched",
		StepDetail:     fmt.Sprintf("patched 25 bytes at 0x%X (token 0x%08X)", scan.TargetOffset, scan.MatchedToken),
		FileStatus:     "modified",
		OriginalSHA256: outcome.OriginalSHA256,
		NewSHA256:      outcome.PatchedSHA256,
		BackupRelPath:  ticket.BackupRelPath,
		Changed:        true,
		SidecarCreated: outcome.CreatedBackup,
		QueueSHASync:   true,
	}, nil
}

func (m *Module) RollbackAction(ctx context.Context, rbCtx patcher.RollbackContext) (patcher.ActionOutcome, error) {
	return patcher.DefaultRollbackAction(ctx, rbCtx)
}

// ScanFile inspects path on disk without modifying it.
func ScanFile(ctx context.Context, path, sceneString string) (scan ScanResult, err error) {
	if err := ctx.Err(); err != nil {
		return ScanResult{}, err
	}
	f, err := os.Open(path)
	if err != nil {
		return ScanResult{}, fmt.Errorf("open %q: %w", path, err)
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("close %q: %w", path, closeErr)
		}
	}()

	info, err := f.Stat()
	if err != nil {
		return ScanResult{}, fmt.Errorf("stat %q: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return ScanResult{}, fmt.Errorf("target %q is not a regular file", path)
	}
	return ScanReader(ctx, f, info.Size(), sceneString)
}

// ScanReader streams r using ReaderAt chunks to locate the 25-byte anti-VM check block.
func ScanReader(ctx context.Context, r io.ReaderAt, size int64, sceneString string) (ScanResult, error) {
	if err := ctx.Err(); err != nil {
		return ScanResult{}, err
	}
	if strings.TrimSpace(sceneString) == "" {
		sceneString = DefaultSceneErrorString
	}

	var resolvedToken uint32
	hasResolved := false
	if meta, err := pecli.ParseCLIMetadata(r, size); err == nil {
		if tok, ok, tokErr := pecli.ExtractUserStringToken(r, size, meta, sceneString); tokErr == nil && ok {
			resolvedToken = tok
			hasResolved = true
		}
	}

	candidates := make([][]byte, 0, 2)
	if hasResolved {
		candidates = append(candidates, makeLDSTRPattern(resolvedToken))
	}
	defaultPat := makeLDSTRPattern(DefaultUnsafeAssemToken)
	if !hasResolved || resolvedToken != DefaultUnsafeAssemToken {
		candidates = append(candidates, defaultPat)
	}

	matchingOffsets, err := findAllPatternsStreaming(ctx, r, size, candidates)
	if err != nil {
		return ScanResult{}, err
	}

	if len(matchingOffsets) == 0 {
		patchedOffsets, findErr := findAllPatternsStreaming(ctx, r, size, [][]byte{unsafeAssemPatchBytes})
		if findErr != nil {
			return ScanResult{}, findErr
		}
		var validPatched []int64
		var postByte [1]byte
		for _, off := range patchedOffsets {
			if off+unsafeAssemBlockLen < size {
				if readErr := pecli.ReadAtExactInto(r, size, off+unsafeAssemBlockLen, postByte[:]); readErr == nil && postByte[0] == 0x28 {
					validPatched = append(validPatched, off)
				}
			}
		}
		if len(validPatched) == 1 {
			tok := DefaultUnsafeAssemToken
			if hasResolved {
				tok = resolvedToken
			}
			return ScanResult{
				TargetOffset:     validPatched[0],
				MatchedToken:     tok,
				ExpectedOrig:     buildUnsafeAssemOrig(tok),
				PatchBytes:       append([]byte(nil), unsafeAssemPatchBytes...),
				IsAlreadyPatched: true,
			}, nil
		}
		return ScanResult{}, fmt.Errorf("%w: unable to locate %q token reference in assembly", patcher.ErrIncompatibleVersion, sceneString)
	}

	type validMatch struct {
		offset int64
		token  uint32
	}
	var valid []validMatch
	var window [unsafeAssemBlockLen + 1]byte
	for _, ldstrPos := range matchingOffsets {
		blockStart := ldstrPos - int64(len(unsafeAssemPrefix))
		if blockStart < 0 || blockStart+unsafeAssemBlockLen+1 > size {
			continue
		}
		if readErr := pecli.ReadAtExactInto(r, size, blockStart, window[:]); readErr != nil {
			continue
		}
		if !bytes.Equal(window[0:3], unsafeAssemPrefix) {
			continue
		}
		if !bytes.Equal(window[8:25], unsafeAssemTail) {
			continue
		}
		if window[25] != 0x28 {
			continue
		}
		tok := binary.LittleEndian.Uint32(window[4:8])
		valid = append(valid, validMatch{offset: blockStart, token: tok})
	}

	if len(valid) == 0 {
		return ScanResult{}, fmt.Errorf("%w: found string token but instruction context around XX.IN::Awake() did not match", patcher.ErrIncompatibleVersion)
	}
	if len(valid) > 1 {
		return ScanResult{}, fmt.Errorf("%w: ambiguous context, found %d matching VM check candidates", patcher.ErrIncompatibleVersion, len(valid))
	}

	m := valid[0]
	return ScanResult{
		TargetOffset:     m.offset,
		MatchedToken:     m.token,
		ExpectedOrig:     buildUnsafeAssemOrig(m.token),
		PatchBytes:       append([]byte(nil), unsafeAssemPatchBytes...),
		IsAlreadyPatched: false,
	}, nil
}

func makeLDSTRPattern(tok uint32) []byte {
	out := make([]byte, 5)
	out[0] = 0x72
	binary.LittleEndian.PutUint32(out[1:5], tok)
	return out
}

func buildUnsafeAssemOrig(tok uint32) []byte {
	out := make([]byte, 0, unsafeAssemBlockLen)
	out = append(out, unsafeAssemPrefix...)
	out = append(out, makeLDSTRPattern(tok)...)
	out = append(out, unsafeAssemTail...)
	return out
}

func findAllPatternsStreaming(ctx context.Context, r io.ReaderAt, size int64, patterns [][]byte) ([]int64, error) {
	maxPatLen := 0
	for _, p := range patterns {
		if len(p) > maxPatLen {
			maxPatLen = len(p)
		}
	}
	if maxPatLen == 0 || size < int64(maxPatLen) {
		return nil, nil
	}

	pool := perf.DefaultPool()
	bufPtr := pool.Acquire()
	defer pool.Release(bufPtr)
	poolBuf := *bufPtr

	overlap := maxPatLen - 1
	chunkBytes := len(poolBuf) - overlap
	if chunkBytes <= 0 {
		chunkBytes = len(poolBuf) / 2
	}
	seen := make(map[int64]struct{})

	for cursor := int64(0); cursor < size; {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		winStart := cursor - int64(overlap)
		if winStart < 0 {
			winStart = 0
		}
		winEnd := cursor + int64(chunkBytes)
		if winEnd > size {
			winEnd = size
		}
		winLen := int(winEnd - winStart)
		var buf []byte
		if winLen <= len(poolBuf) {
			buf = poolBuf[:winLen]
			if err := pecli.ReadAtExactInto(r, size, winStart, buf); err != nil {
				if errors.Is(err, pecli.ErrIncompatibleMetadata) {
					return nil, fmt.Errorf("%w: %v", patcher.ErrIncompatibleVersion, err)
				}
				return nil, err
			}
		} else {
			var err error
			buf, err = pecli.ReadAtExact(r, size, winStart, winLen)
			if err != nil {
				if errors.Is(err, pecli.ErrIncompatibleMetadata) {
					return nil, fmt.Errorf("%w: %v", patcher.ErrIncompatibleVersion, err)
				}
				return nil, err
			}
		}

		for _, pat := range patterns {
			from := 0
			for {
				idx := bytes.Index(buf[from:], pat)
				if idx == -1 {
					break
				}
				absOff := winStart + int64(from+idx)
				seen[absOff] = struct{}{}
				from += idx + 1
			}
		}
		cursor = winEnd
	}

	offsets := make([]int64, 0, len(seen))
	for off := range seen {
		offsets = append(offsets, off)
	}
	sort.Slice(offsets, func(i, j int) bool { return offsets[i] < offsets[j] })
	return offsets, nil
}
