package patcher

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
)

const (
	// DefaultSceneErrorString is the UserString token target inside XX.IN::Awake().
	DefaultSceneErrorString = "SceneCannotLaunch_InvalidEnviroment"
	// DefaultUnsafeAssemToken is the fallback v0.30 UserString token if #US resolution fails.
	DefaultUnsafeAssemToken uint32 = 0x7000E3FE
	unsafeAssemBlockLen            = 25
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

// UnsafeAssemScan captures the located XX.IN::Awake anti-VM block or already-patched state.
type UnsafeAssemScan struct {
	TargetOffset     int64
	MatchedToken     uint32
	ExpectedOrig     []byte
	PatchBytes       []byte
	IsAlreadyPatched bool
}

// ScanUnsafeAssemFile inspects path on disk without modifying it.
func ScanUnsafeAssemFile(ctx context.Context, path, sceneString string) (scan UnsafeAssemScan, err error) {
	if err := ctx.Err(); err != nil {
		return UnsafeAssemScan{}, err
	}
	f, err := os.Open(path)
	if err != nil {
		return UnsafeAssemScan{}, fmt.Errorf("open %q: %w", path, err)
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("close %q: %w", path, closeErr)
		}
	}()

	info, err := f.Stat()
	if err != nil {
		return UnsafeAssemScan{}, fmt.Errorf("stat %q: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return UnsafeAssemScan{}, fmt.Errorf("target %q is not a regular file", path)
	}
	return ScanUnsafeAssemReader(ctx, f, info.Size(), sceneString)
}

// ScanUnsafeAssemReader streams r using ReaderAt chunks to locate the 25-byte anti-VM check block.
func ScanUnsafeAssemReader(ctx context.Context, r io.ReaderAt, size int64, sceneString string) (UnsafeAssemScan, error) {
	if err := ctx.Err(); err != nil {
		return UnsafeAssemScan{}, err
	}
	if strings.TrimSpace(sceneString) == "" {
		sceneString = DefaultSceneErrorString
	}

	var resolvedToken uint32
	hasResolved := false
	if meta, err := ParseCLIMetadata(r, size); err == nil {
		if tok, ok, tokErr := ExtractUserStringToken(r, size, meta, sceneString); tokErr == nil && ok {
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
		return UnsafeAssemScan{}, err
	}

	if len(matchingOffsets) == 0 {
		patchedOffsets, findErr := findAllPatternsStreaming(ctx, r, size, [][]byte{unsafeAssemPatchBytes})
		if findErr != nil {
			return UnsafeAssemScan{}, findErr
		}
		var validPatched []int64
		for _, off := range patchedOffsets {
			if off+unsafeAssemBlockLen < size {
				postByte, readErr := readAtExact(r, size, off+unsafeAssemBlockLen, 1)
				if readErr == nil && postByte[0] == 0x28 {
					validPatched = append(validPatched, off)
				}
			}
		}
		if len(validPatched) == 1 {
			tok := DefaultUnsafeAssemToken
			if hasResolved {
				tok = resolvedToken
			}
			return UnsafeAssemScan{
				TargetOffset:     validPatched[0],
				MatchedToken:     tok,
				ExpectedOrig:     buildUnsafeAssemOrig(tok),
				PatchBytes:       append([]byte(nil), unsafeAssemPatchBytes...),
				IsAlreadyPatched: true,
			}, nil
		}
		return UnsafeAssemScan{}, fmt.Errorf("%w: unable to locate %q token reference in assembly", ErrIncompatibleVersion, sceneString)
	}

	type validMatch struct {
		offset int64
		token  uint32
	}
	var valid []validMatch
	for _, ldstrPos := range matchingOffsets {
		blockStart := ldstrPos - int64(len(unsafeAssemPrefix))
		if blockStart < 0 || blockStart+unsafeAssemBlockLen+1 > size {
			continue
		}
		window, readErr := readAtExact(r, size, blockStart, unsafeAssemBlockLen+1)
		if readErr != nil {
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
		return UnsafeAssemScan{}, fmt.Errorf("%w: found string token but instruction context around XX.IN::Awake() did not match", ErrIncompatibleVersion)
	}
	if len(valid) > 1 {
		return UnsafeAssemScan{}, fmt.Errorf("%w: ambiguous context, found %d matching VM check candidates", ErrIncompatibleVersion, len(valid))
	}

	m := valid[0]
	return UnsafeAssemScan{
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

	const chunkBytes = 64 * 1024
	overlap := maxPatLen - 1
	seen := make(map[int64]struct{})

	for cursor := int64(0); cursor < size; {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		winStart := cursor - int64(overlap)
		if winStart < 0 {
			winStart = 0
		}
		winEnd := cursor + chunkBytes
		if winEnd > size {
			winEnd = size
		}
		buf, err := readAtExact(r, size, winStart, int(winEnd-winStart))
		if err != nil {
			return nil, err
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
