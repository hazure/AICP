// Package pecli provides streaming bounds-checked PE32/PE32+ and ECMA-335 CLI
// metadata parsing without loading whole assemblies into memory.
package pecli

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf16"

	"github.com/hazure/aicp/internal/perf"
)

const (
	peOptionalMagic32 = 0x10B
	peOptionalMagic64 = 0x20B
	cliMetadataSig    = 0x424A5342 // "BSJB"
	maxCLIStreamBytes = 32 << 20   // 32 MiB safety bound for metadata heap slices
)

// ErrIncompatibleMetadata indicates invalid PE headers or unsupported ECMA-335 metadata.
var ErrIncompatibleMetadata = errors.New("incompatible PE/CLI metadata")

// SectionHeader describes a single PE section entry.
type SectionHeader struct {
	VirtualSize uint32
	VirtualAddr uint32
	RawSize     uint32
	RawPtr      uint32
}

// StreamSpan locates a CLI metadata stream inside the file.
type StreamSpan struct {
	Offset int64
	Size   uint32
}

// CLIMetadata captures parsed PE section mappings and CLI stream spans.
type CLIMetadata struct {
	Sections []SectionHeader
	Streams  map[string]StreamSpan
	MetaOff  int64
	MetaSize uint32
}

// MethodDefInfo describes a resolved concrete CIL method entry.
type MethodDefInfo struct {
	Token         uint32
	DeclaringType string
	MethodName    string
	FullName      string
	RVA           uint32
	FileOffset    int64
	SecEnd        int64
	SigIdx        uint32
}

// MethodPatchPlan describes an in-place zero-shift method header+body replacement.
type MethodPatchPlan struct {
	Method           MethodDefInfo
	HeaderKind       string
	OrigCodeSize     uint32
	ReturnLabel      string
	ExpectedOrig     []byte
	PatchBytes       []byte
	IsAlreadyPatched bool
}

// ReadAtExact reads exactly n bytes at off within size, failing on out-of-bounds reads.
func ReadAtExact(r io.ReaderAt, size int64, off int64, n int) ([]byte, error) {
	if n == 0 {
		if off < 0 || off > size {
			return nil, fmt.Errorf("%w: out-of-bounds read at 0x%X (len=%d, size=%d)", ErrIncompatibleMetadata, off, n, size)
		}
		return nil, nil
	}
	buf := make([]byte, n)
	if err := ReadAtExactInto(r, size, off, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

// ReadAtExactInto fills dst with bytes from r at off within size using zero extra allocations.
func ReadAtExactInto(r io.ReaderAt, size int64, off int64, dst []byte) error {
	n := len(dst)
	if off < 0 || int64(n) > size-off {
		return fmt.Errorf("%w: out-of-bounds read at 0x%X (len=%d, size=%d)", ErrIncompatibleMetadata, off, n, size)
	}
	if n == 0 {
		return nil
	}
	readN, err := r.ReadAt(dst, off)
	if err != nil && err != io.EOF {
		return fmt.Errorf("read at 0x%X: %w", off, err)
	}
	if readN != n {
		return fmt.Errorf("%w: short read at 0x%X: expected %d, got %d", ErrIncompatibleMetadata, off, n, readN)
	}
	return nil
}

// RVAToOffsetAndLimit maps an RVA to a file offset and containing section raw end bound.
func (m *CLIMetadata) RVAToOffsetAndLimit(rva uint32, fileSize int64) (int64, int64, bool) {
	for _, sec := range m.Sections {
		span := sec.VirtualSize
		if sec.RawSize > span {
			span = sec.RawSize
		}
		if sec.VirtualAddr <= rva && rva < sec.VirtualAddr+span {
			delta := rva - sec.VirtualAddr
			if delta < sec.RawSize {
				off := int64(sec.RawPtr) + int64(delta)
				secEnd := int64(sec.RawPtr) + int64(sec.RawSize)
				if secEnd > fileSize {
					secEnd = fileSize
				}
				if off < secEnd {
					return off, secEnd, true
				}
			}
		}
	}
	return 0, 0, false
}

// ParseCLIMetadata parses PE32/PE32+ headers, section table, CLR header, and CLI metadata streams.
func ParseCLIMetadata(r io.ReaderAt, size int64) (*CLIMetadata, error) {
	if r == nil || size < 0x40 {
		return nil, fmt.Errorf("%w: invalid PE format: file too small", ErrIncompatibleMetadata)
	}
	var dosHdr [0x40]byte
	if err := ReadAtExactInto(r, size, 0, dosHdr[:]); err != nil {
		return nil, err
	}
	if dosHdr[0] != 'M' || dosHdr[1] != 'Z' {
		return nil, fmt.Errorf("%w: invalid PE format: missing MZ signature", ErrIncompatibleMetadata)
	}
	peOff := int64(binary.LittleEndian.Uint32(dosHdr[0x3C:0x40]))
	if peOff+0x18 > size {
		return nil, fmt.Errorf("%w: invalid PE format: out-of-bounds PE header offset", ErrIncompatibleMetadata)
	}
	var coffHdr [0x18]byte
	if err := ReadAtExactInto(r, size, peOff, coffHdr[:]); err != nil {
		return nil, err
	}
	if string(coffHdr[0:4]) != "PE\x00\x00" {
		return nil, fmt.Errorf("%w: invalid PE format: missing PE signature", ErrIncompatibleMetadata)
	}

	numSections := int(binary.LittleEndian.Uint16(coffHdr[0x06:0x08]))
	optHdrSize := int(binary.LittleEndian.Uint16(coffHdr[0x14:0x16]))
	optOff := peOff + 0x18
	if optHdrSize < 0x60 || optOff+int64(optHdrSize) > size {
		return nil, fmt.Errorf("%w: invalid PE format: truncated Optional Header", ErrIncompatibleMetadata)
	}
	var optStack [0xF0]byte
	var optHdr []byte
	if optHdrSize <= len(optStack) {
		optHdr = optStack[:optHdrSize]
		if err := ReadAtExactInto(r, size, optOff, optHdr); err != nil {
			return nil, err
		}
	} else {
		var err error
		optHdr, err = ReadAtExact(r, size, optOff, optHdrSize)
		if err != nil {
			return nil, err
		}
	}

	magic := binary.LittleEndian.Uint16(optHdr[0:2])
	var numRVAOff, clrDirOff int
	switch magic {
	case peOptionalMagic32:
		numRVAOff = 92
		clrDirOff = 208
	case peOptionalMagic64:
		numRVAOff = 108
		clrDirOff = 224
	default:
		return nil, fmt.Errorf("%w: unsupported PE Optional Header magic 0x%04X", ErrIncompatibleMetadata, magic)
	}

	if numRVAOff+4 > optHdrSize {
		return nil, fmt.Errorf("%w: invalid PE format: truncated NumberOfRvaAndSizes", ErrIncompatibleMetadata)
	}
	numRVA := binary.LittleEndian.Uint32(optHdr[numRVAOff : numRVAOff+4])
	if numRVA < 15 || clrDirOff+8 > optHdrSize {
		return nil, fmt.Errorf("%w: not a valid .NET assembly: missing CLR Data Directory", ErrIncompatibleMetadata)
	}

	clrRVA := binary.LittleEndian.Uint32(optHdr[clrDirOff : clrDirOff+4])
	clrSize := binary.LittleEndian.Uint32(optHdr[clrDirOff+4 : clrDirOff+8])
	if clrRVA == 0 || clrSize < 72 {
		return nil, fmt.Errorf("%w: not a valid .NET assembly: empty or invalid CLR header", ErrIncompatibleMetadata)
	}

	secHdrOff := optOff + int64(optHdrSize)
	if numSections == 0 || secHdrOff+int64(numSections)*40 > size {
		return nil, fmt.Errorf("%w: invalid PE format: truncated or empty section table", ErrIncompatibleMetadata)
	}
	secBytes, err := ReadAtExact(r, size, secHdrOff, numSections*40)
	if err != nil {
		return nil, err
	}
	sections := make([]SectionHeader, numSections)
	for i := 0; i < numSections; i++ {
		off := i * 40
		sections[i] = SectionHeader{
			VirtualSize: binary.LittleEndian.Uint32(secBytes[off+8 : off+12]),
			VirtualAddr: binary.LittleEndian.Uint32(secBytes[off+12 : off+16]),
			RawSize:     binary.LittleEndian.Uint32(secBytes[off+16 : off+20]),
			RawPtr:      binary.LittleEndian.Uint32(secBytes[off+20 : off+24]),
		}
	}

	meta := &CLIMetadata{
		Sections: sections,
		Streams:  make(map[string]StreamSpan),
	}

	clrOff, clrSecEnd, ok := meta.RVAToOffsetAndLimit(clrRVA, size)
	if !ok || clrOff+72 > clrSecEnd {
		return nil, fmt.Errorf("%w: unable to resolve CLR Runtime Header within PE sections", ErrIncompatibleMetadata)
	}
	var clrHdr [72]byte
	if err := ReadAtExactInto(r, size, clrOff, clrHdr[:]); err != nil {
		return nil, err
	}
	metaRVA := binary.LittleEndian.Uint32(clrHdr[8:12])
	metaSize := binary.LittleEndian.Uint32(clrHdr[12:16])

	metaOff, metaSecEnd, ok := meta.RVAToOffsetAndLimit(metaRVA, size)
	if !ok || metaSize < 16 || metaOff+16 > metaSecEnd {
		return nil, fmt.Errorf("%w: unable to resolve CLI Metadata Root within PE sections", ErrIncompatibleMetadata)
	}
	var metaHdr [16]byte
	if err := ReadAtExactInto(r, size, metaOff, metaHdr[:]); err != nil {
		return nil, err
	}
	if binary.LittleEndian.Uint32(metaHdr[0:4]) != cliMetadataSig {
		return nil, fmt.Errorf("%w: invalid CLI Metadata Root signature (expected BSJB)", ErrIncompatibleMetadata)
	}
	vlen := binary.LittleEndian.Uint32(metaHdr[12:16])
	if vlen > 256 {
		return nil, fmt.Errorf("%w: malformed CLI Metadata version string length %d", ErrIncompatibleMetadata, vlen)
	}

	metaEnd := metaOff + int64(metaSize)
	if metaEnd > size {
		metaEnd = size
	}
	streamsOff := metaOff + 16 + int64(vlen)
	streamsLimit := metaEnd
	if metaSecEnd < streamsLimit {
		streamsLimit = metaSecEnd
	}
	if streamsOff+4 > streamsLimit {
		return nil, fmt.Errorf("%w: truncated CLI Metadata Streams Header", ErrIncompatibleMetadata)
	}

	hdrSpanLen := int(metaEnd - streamsOff)
	if hdrSpanLen > 65536 {
		hdrSpanLen = 65536
	}
	streamHdrBuf, err := ReadAtExact(r, size, streamsOff, hdrSpanLen)
	if err != nil {
		return nil, err
	}
	numStreams := int(binary.LittleEndian.Uint16(streamHdrBuf[2:4]))
	p := 4
	for i := 0; i < numStreams; i++ {
		if p+8 > len(streamHdrBuf) {
			return nil, fmt.Errorf("%w: truncated CLI Metadata stream descriptor", ErrIncompatibleMetadata)
		}
		sRelOff := binary.LittleEndian.Uint32(streamHdrBuf[p : p+4])
		sSize := binary.LittleEndian.Uint32(streamHdrBuf[p+4 : p+8])
		p += 8

		var nameBuf []byte
		foundNul := false
		for j := 0; j < 32 && p < len(streamHdrBuf); j++ {
			ch := streamHdrBuf[p]
			p++
			if ch == 0 {
				foundNul = true
				break
			}
			nameBuf = append(nameBuf, ch)
		}
		if !foundNul {
			return nil, fmt.Errorf("%w: malformed CLI Metadata stream name", ErrIncompatibleMetadata)
		}

		absPosFromMeta := int(streamsOff-metaOff) + p
		if rem := absPosFromMeta % 4; rem != 0 {
			p += 4 - rem
		}
		if p > len(streamHdrBuf) {
			return nil, fmt.Errorf("%w: truncated CLI Metadata stream header padding", ErrIncompatibleMetadata)
		}

		absStreamOff := metaOff + int64(sRelOff)
		if uint64(sRelOff)+uint64(sSize) > uint64(metaSize) || absStreamOff+int64(sSize) > size {
			return nil, fmt.Errorf("%w: CLI stream %q out of bounds", ErrIncompatibleMetadata, string(nameBuf))
		}
		meta.Streams[string(nameBuf)] = StreamSpan{Offset: absStreamOff, Size: sSize}
	}
	meta.MetaOff = metaOff
	meta.MetaSize = metaSize
	return meta, nil
}

// ExtractUserStringToken scans #US in streaming chunks for target (UTF-16LE + trailing flag)
// and resolves its 4-byte ECMA-335 UserString token (0x70xxxxxx).
func ExtractUserStringToken(r io.ReaderAt, size int64, meta *CLIMetadata, target string) (uint32, bool, error) {
	if meta == nil {
		return 0, false, nil
	}
	span, ok := meta.Streams["#US"]
	if !ok || span.Size == 0 {
		return 0, false, nil
	}

	targetUTF16 := encodeUTF16LE(target)
	if len(targetUTF16) == 0 {
		return 0, false, nil
	}
	expectedLen := uint32(len(targetUTF16) + 1)

	usStart := span.Offset
	usEnd := span.Offset + int64(span.Size)
	if usEnd > size {
		return 0, false, fmt.Errorf("%w: #US stream exceeds file size", ErrIncompatibleMetadata)
	}

	pool := perf.DefaultPool()
	bufPtr := pool.Acquire()
	defer pool.Release(bufPtr)
	poolBuf := *bufPtr

	overlap := 4 + len(targetUTF16) + 1
	chunkBytes := len(poolBuf) - overlap
	if chunkBytes <= 0 {
		chunkBytes = len(poolBuf) / 2
	}
	for cursor := usStart; cursor < usEnd; {
		winStart := cursor - int64(overlap)
		if winStart < usStart {
			winStart = usStart
		}
		winEnd := cursor + int64(chunkBytes)
		if winEnd > usEnd {
			winEnd = usEnd
		}
		winLen := int(winEnd - winStart)
		var buf []byte
		if winLen <= len(poolBuf) {
			buf = poolBuf[:winLen]
			if err := ReadAtExactInto(r, size, winStart, buf); err != nil {
				return 0, false, err
			}
		} else {
			var err error
			buf, err = ReadAtExact(r, size, winStart, winLen)
			if err != nil {
				return 0, false, err
			}
		}

		searchFrom := 0
		for {
			idx := bytes.Index(buf[searchFrom:], targetUTF16)
			if idx == -1 {
				break
			}
			pos := searchFrom + idx
			absPos := winStart + int64(pos)
			trailPos := pos + len(targetUTF16)
			if trailPos < len(buf) && (buf[trailPos] == 0x00 || buf[trailPos] == 0x01) {
				if pos >= 1 {
					b0 := buf[pos-1]
					if (b0&0x80) == 0 && uint32(b0) == expectedLen {
						return 0x70000000 | uint32(absPos-1-usStart), true, nil
					}
				}
				if pos >= 2 {
					b0, b1 := buf[pos-2], buf[pos-1]
					if (b0&0xC0) == 0x80 && ((uint32(b0&0x3F)<<8)|uint32(b1)) == expectedLen {
						return 0x70000000 | uint32(absPos-2-usStart), true, nil
					}
				}
				if pos >= 4 {
					b0, b1, b2, b3 := buf[pos-4], buf[pos-3], buf[pos-2], buf[pos-1]
					if (b0 & 0xE0) == 0xC0 {
						val := (uint32(b0&0x1F) << 24) | (uint32(b1) << 16) | (uint32(b2) << 8) | uint32(b3)
						if val == expectedLen {
							return 0x70000000 | uint32(absPos-4-usStart), true, nil
						}
					}
				}
			}
			searchFrom = pos + len(targetUTF16)
		}
		cursor = winEnd
	}
	return 0, false, nil
}

func encodeUTF16LE(s string) []byte {
	encoded := utf16.Encode([]rune(s))
	out := make([]byte, len(encoded)*2)
	for i, v := range encoded {
		binary.LittleEndian.PutUint16(out[i*2:], v)
	}
	return out
}

func readStreamBytes(r io.ReaderAt, size int64, span StreamSpan, name string) ([]byte, error) {
	if span.Size > maxCLIStreamBytes {
		return nil, fmt.Errorf("%w: CLI stream %q size (%d) exceeds safety limit", ErrIncompatibleMetadata, name, span.Size)
	}
	return ReadAtExact(r, size, span.Offset, int(span.Size))
}

func readCompressedUint(buf []byte, pos, end int) (uint32, int, error) {
	if pos >= end {
		return 0, pos, fmt.Errorf("%w: truncated compressed integer in #Blob", ErrIncompatibleMetadata)
	}
	b0 := buf[pos]
	if (b0 & 0x80) == 0 {
		return uint32(b0), pos + 1, nil
	}
	if (b0 & 0xC0) == 0x80 {
		if pos+2 > end {
			return 0, pos, fmt.Errorf("%w: truncated 2-byte compressed integer in #Blob", ErrIncompatibleMetadata)
		}
		return (uint32(b0&0x3F) << 8) | uint32(buf[pos+1]), pos + 2, nil
	}
	if (b0 & 0xE0) == 0xC0 {
		if pos+4 > end {
			return 0, pos, fmt.Errorf("%w: truncated 4-byte compressed integer in #Blob", ErrIncompatibleMetadata)
		}
		val := (uint32(b0&0x1F) << 24) | (uint32(buf[pos+1]) << 16) | (uint32(buf[pos+2]) << 8) | uint32(buf[pos+3])
		return val, pos + 4, nil
	}
	return 0, pos, fmt.Errorf("%w: invalid compressed integer leading byte 0x%02X", ErrIncompatibleMetadata, b0)
}

// DecodeReturnTypeStub inspects a MethodDefSig inside #Blob (or applies forceMode)
// to emit a stack-safe CIL return stub.
func DecodeReturnTypeStub(blob []byte, sigIdx uint32, forceMode string) (stub []byte, reqStack uint16, retLabel string, err error) {
	switch strings.ToLower(strings.TrimSpace(forceMode)) {
	case "", "auto":
		// inspect #Blob below
	case "false":
		return []byte{0x16, 0x2A}, 1, "forced:bool(ldc.i4.0; ret)", nil
	case "void":
		return []byte{0x2A}, 0, "forced:void(ret)", nil
	default:
		return nil, 0, "", fmt.Errorf("%w: unsupported unmosaic mode %q", ErrIncompatibleMetadata, forceMode)
	}

	if sigIdx == 0 || int(sigIdx) >= len(blob) {
		return nil, 0, "", fmt.Errorf("%w: invalid MethodDef signature #Blob index 0x%X", ErrIncompatibleMetadata, sigIdx)
	}
	sigLen, p, err := readCompressedUint(blob, int(sigIdx), len(blob))
	if err != nil {
		return nil, 0, "", err
	}
	sigEnd := p + int(sigLen)
	if sigLen < 3 || sigEnd > len(blob) {
		return nil, 0, "", fmt.Errorf("%w: malformed or truncated MethodDefSig blob", ErrIncompatibleMetadata)
	}

	callConv := blob[p]
	p++
	if callConv&0x10 != 0 {
		_, p, err = readCompressedUint(blob, p, sigEnd)
		if err != nil {
			return nil, 0, "", err
		}
	}
	_, p, err = readCompressedUint(blob, p, sigEnd)
	if err != nil {
		return nil, 0, "", err
	}
	for p < sigEnd && (blob[p] == 0x1F || blob[p] == 0x20) {
		p++
		_, p, err = readCompressedUint(blob, p, sigEnd)
		if err != nil {
			return nil, 0, "", err
		}
	}
	if p >= sigEnd {
		return nil, 0, "", fmt.Errorf("%w: truncated RetType in MethodDefSig", ErrIncompatibleMetadata)
	}

	elemType := blob[p]
	switch elemType {
	case 0x01:
		return []byte{0x2A}, 0, "void (ret)", nil
	case 0x02:
		return []byte{0x16, 0x2A}, 1, "bool (ldc.i4.0; ret)", nil
	case 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09:
		return []byte{0x16, 0x2A}, 1, fmt.Sprintf("int32-compat[0x%02X] (ldc.i4.0; ret)", elemType), nil
	case 0x0A, 0x0B:
		return []byte{0x16, 0x6A, 0x2A}, 1, "int64 (ldc.i4.0; conv.i8; ret)", nil
	case 0x0C:
		return []byte{0x22, 0x00, 0x00, 0x00, 0x00, 0x2A}, 1, "float32 (ldc.r4 0.0; ret)", nil
	case 0x0D:
		return []byte{0x23, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x2A}, 1, "float64 (ldc.r8 0.0; ret)", nil
	case 0x0E, 0x12, 0x14, 0x1C, 0x1D:
		return []byte{0x14, 0x2A}, 1, fmt.Sprintf("ref[0x%02X] (ldnull; ret)", elemType), nil
	case 0x15:
		if p+1 < sigEnd && blob[p+1] == 0x12 {
			return []byte{0x14, 0x2A}, 1, "generic-class (ldnull; ret)", nil
		}
	case 0x0F, 0x18, 0x19, 0x1B:
		return []byte{0x16, 0xD3, 0x2A}, 1, "nint (ldc.i4.0; conv.i; ret)", nil
	}
	return nil, 0, "", fmt.Errorf("%w: unsupported MethodDef return ELEMENT_TYPE 0x%02X", ErrIncompatibleMetadata, elemType)
}

// LocateMethodDefs walks TypeDef (0x02) and MethodDef (0x06) CLI tables to locate
// concrete CIL implementations matching methodName and optional typeFilter.
func LocateMethodDefs(r io.ReaderAt, size int64, meta *CLIMetadata, methodName, typeFilter string) ([]MethodDefInfo, []byte, error) {
	if meta == nil {
		return nil, nil, fmt.Errorf("%w: CLI metadata is nil", ErrIncompatibleMetadata)
	}
	tildeSpan, ok := meta.Streams["#~"]
	if !ok {
		tildeSpan, ok = meta.Streams["#-"]
	}
	if !ok {
		return nil, nil, fmt.Errorf("%w: CLI metadata missing '#~' / '#-' tables stream", ErrIncompatibleMetadata)
	}
	strSpan, hasStrings := meta.Streams["#Strings"]
	blobSpan, hasBlob := meta.Streams["#Blob"]
	if !hasStrings || !hasBlob {
		return nil, nil, fmt.Errorf("%w: CLI metadata missing '#Strings' or '#Blob' heap", ErrIncompatibleMetadata)
	}

	tilde, err := readStreamBytes(r, size, tildeSpan, "#~")
	if err != nil {
		return nil, nil, err
	}
	stringsHeap, err := readStreamBytes(r, size, strSpan, "#Strings")
	if err != nil {
		return nil, nil, err
	}
	blobHeap, err := readStreamBytes(r, size, blobSpan, "#Blob")
	if err != nil {
		return nil, nil, err
	}

	if len(tilde) < 24 {
		return nil, nil, fmt.Errorf("%w: truncated CLI '#~' metadata table header", ErrIncompatibleMetadata)
	}
	heapSizes := tilde[6]
	validMask := binary.LittleEndian.Uint64(tilde[8:16])

	strIdxSz := 2
	if heapSizes&0x01 != 0 {
		strIdxSz = 4
	}
	guidIdxSz := 2
	if heapSizes&0x02 != 0 {
		guidIdxSz = 4
	}
	blobIdxSz := 2
	if heapSizes&0x04 != 0 {
		blobIdxSz = 4
	}

	tp := 24
	var rows [64]uint32
	for tblID := 0; tblID < 64; tblID++ {
		if (validMask>>tblID)&1 != 0 {
			if tp+4 > len(tilde) {
				return nil, nil, fmt.Errorf("%w: truncated CLI table row-count array", ErrIncompatibleMetadata)
			}
			rows[tblID] = binary.LittleEndian.Uint32(tilde[tp : tp+4])
			tp += 4
		}
	}
	if heapSizes&0x40 != 0 {
		if tp+4 > len(tilde) {
			return nil, nil, fmt.Errorf("%w: truncated CLI ExtraData header", ErrIncompatibleMetadata)
		}
		tp += 4
	}

	tblIdxSz := func(tID int) int {
		if rows[tID] >= 65536 {
			return 4
		}
		return 2
	}
	codedIdxSz := func(tagBits uint, tblIDs ...int) int {
		limit := uint32(1) << (16 - tagBits)
		for _, t := range tblIDs {
			if rows[t] >= limit {
				return 4
			}
		}
		return 2
	}
	readIdx := func(off, sz int) uint32 {
		if sz == 4 {
			return binary.LittleEndian.Uint32(tilde[off : off+4])
		}
		return uint32(binary.LittleEndian.Uint16(tilde[off : off+2]))
	}
	readString := func(idx uint32) (string, error) {
		if idx == 0 {
			return "", nil
		}
		if int(idx) >= len(stringsHeap) {
			return "", fmt.Errorf("%w: #Strings index 0x%X out of bounds", ErrIncompatibleMetadata, idx)
		}
		rel := bytes.IndexByte(stringsHeap[idx:], 0)
		if rel < 0 {
			return "", fmt.Errorf("%w: unterminated string in #Strings at 0x%X", ErrIncompatibleMetadata, idx)
		}
		return string(stringsHeap[idx : int(idx)+rel]), nil
	}

	modRowSz := int64(2 + strIdxSz + 3*guidIdxSz)
	trefRowSz := int64(codedIdxSz(2, 0x00, 0x1A, 0x23, 0x01) + 2*strIdxSz)
	tdefRowSz := int64(4 + 2*strIdxSz + codedIdxSz(2, 0x02, 0x01, 0x1B) + tblIdxSz(0x04) + tblIdxSz(0x06))
	fptrRowSz := int64(tblIdxSz(0x04))
	fldRowSz := int64(2 + strIdxSz + blobIdxSz)
	mptrRowSz := int64(tblIdxSz(0x06))
	mdefRowSz := int64(4 + 2 + 2 + strIdxSz + blobIdxSz + tblIdxSz(0x08))

	cursor := int64(tp)
	cursor += int64(rows[0x00]) * modRowSz
	cursor += int64(rows[0x01]) * trefRowSz
	tdefOff64 := cursor
	tdefEnd64 := tdefOff64 + int64(rows[0x02])*tdefRowSz
	mdefOff64 := tdefEnd64 + int64(rows[0x03])*fptrRowSz + int64(rows[0x04])*fldRowSz + int64(rows[0x05])*mptrRowSz
	mdefEnd64 := mdefOff64 + int64(rows[0x06])*mdefRowSz
	if cursor < 0 || tdefOff64 < 0 || mdefOff64 < 0 || mdefEnd64 > int64(len(tilde)) {
		return nil, nil, fmt.Errorf("%w: CLI MethodDef table extends beyond '#~' stream bounds", ErrIncompatibleMetadata)
	}
	tdefOff := int(tdefOff64)
	mdefOff := int(mdefOff64)

	type typedefSpan struct {
		methodList uint32
		fullName   string
	}
	mlistIdxSz := tblIdxSz(0x06)
	mlistFieldOff := int(tdefRowSz) - mlistIdxSz
	typedefSpans := make([]typedefSpan, 0, rows[0x02])
	for i := 0; i < int(rows[0x02]); i++ {
		ro := tdefOff + i*int(tdefRowSz)
		tname, err := readString(readIdx(ro+4, strIdxSz))
		if err != nil {
			return nil, nil, err
		}
		tns, err := readString(readIdx(ro+4+strIdxSz, strIdxSz))
		if err != nil {
			return nil, nil, err
		}
		mlist := readIdx(ro+mlistFieldOff, mlistIdxSz)
		fullType := tname
		if tns != "" {
			fullType = tns + "." + tname
		}
		typedefSpans = append(typedefSpans, typedefSpan{methodList: mlist, fullName: fullType})
	}

	ownerType := func(rid uint32) string {
		if len(typedefSpans) == 0 {
			return "<Global>"
		}
		lo, hi := 0, len(typedefSpans)-1
		res := 0
		for lo <= hi {
			mid := (lo + hi) / 2
			if typedefSpans[mid].methodList <= rid {
				res = mid
				lo = mid + 1
			} else {
				hi = mid - 1
			}
		}
		return typedefSpans[res].fullName
	}

	var exactHits []MethodDefInfo
	var ciHits []MethodDefInfo
	lowerFilter := strings.ToLower(strings.TrimSpace(typeFilter))

	for idx := 0; idx < int(rows[0x06]); idx++ {
		ro := mdefOff + idx*int(mdefRowSz)
		rva := binary.LittleEndian.Uint32(tilde[ro : ro+4])
		implFlags := binary.LittleEndian.Uint16(tilde[ro+4 : ro+6])
		flags := binary.LittleEndian.Uint16(tilde[ro+6 : ro+8])
		if rva == 0 || (implFlags&0x1003) != 0 || (flags&0x2400) != 0 {
			continue
		}

		mName, err := readString(readIdx(ro+8, strIdxSz))
		if err != nil {
			return nil, nil, err
		}
		isExact := mName == methodName
		isCI := !isExact && strings.EqualFold(mName, methodName)
		if !isExact && !isCI {
			continue
		}

		rid := uint32(idx + 1)
		declType := ownerType(rid)
		if lowerFilter != "" && !strings.Contains(strings.ToLower(declType), lowerFilter) {
			continue
		}

		sigIdx := readIdx(ro+8+strIdxSz, blobIdxSz)
		fileOff, secEnd, ok := meta.RVAToOffsetAndLimit(rva, size)
		var mappedOff int64 = -1
		if ok {
			mappedOff = fileOff
		}
		info := MethodDefInfo{
			Token:         0x06000000 | rid,
			DeclaringType: declType,
			MethodName:    mName,
			FullName:      declType + "::" + mName,
			RVA:           rva,
			FileOffset:    mappedOff,
			SecEnd:        secEnd,
			SigIdx:        sigIdx,
		}
		if isExact {
			exactHits = append(exactHits, info)
		} else {
			ciHits = append(ciHits, info)
		}
	}

	matched := exactHits
	if len(matched) == 0 {
		matched = ciHits
	}
	if len(matched) == 0 {
		return nil, nil, fmt.Errorf("%w: unable to locate concrete CIL method %q", ErrIncompatibleMetadata, methodName)
	}

	seenRVA := make(map[uint32]struct{}, len(matched))
	deduped := make([]MethodDefInfo, 0, len(matched))
	for _, info := range matched {
		if _, dup := seenRVA[info.RVA]; dup {
			continue
		}
		seenRVA[info.RVA] = struct{}{}
		deduped = append(deduped, info)
	}
	return deduped, blobHeap, nil
}

// BuildMethodPatchPlan inspects Tiny or Fat CIL method headers at info.FileOffset
// and constructs an equal-length zero-shift replacement plan.
func BuildMethodPatchPlan(r io.ReaderAt, size int64, info MethodDefInfo, stub []byte, reqStack uint16, retLabel string) (MethodPatchPlan, error) {
	if info.FileOffset < 0 || info.FileOffset >= info.SecEnd {
		return MethodPatchPlan{}, fmt.Errorf("%w: method %s RVA 0x%X could not be mapped to file", ErrIncompatibleMetadata, info.FullName, info.RVA)
	}
	var firstByteBuf [1]byte
	if err := ReadAtExactInto(r, size, info.FileOffset, firstByteBuf[:]); err != nil {
		return MethodPatchPlan{}, err
	}
	b0 := firstByteBuf[0]
	formatBits := b0 & 0x03
	stubLen := len(stub)

	switch formatBits {
	case 0x02: // CorILMethod_TinyFormat
		origCodeSize := uint32(b0 >> 2)
		totalLen := 1 + int(origCodeSize)
		if info.FileOffset+int64(totalLen) > info.SecEnd {
			return MethodPatchPlan{}, fmt.Errorf("%w: tiny method %s body (%d B) exceeds section bounds", ErrIncompatibleMetadata, info.FullName, origCodeSize)
		}
		origSlice, err := ReadAtExact(r, size, info.FileOffset, totalLen)
		if err != nil {
			return MethodPatchPlan{}, err
		}
		body := origSlice[1:]
		if int(origCodeSize) >= stubLen && bytes.Equal(body[:stubLen], stub) && allZeroBytes(body[stubLen:]) {
			return MethodPatchPlan{
				Method:           info,
				HeaderKind:       "Tiny",
				OrigCodeSize:     origCodeSize,
				ReturnLabel:      retLabel,
				ExpectedOrig:     origSlice,
				PatchBytes:       origSlice,
				IsAlreadyPatched: true,
			}, nil
		}
		if int(origCodeSize) < stubLen {
			return MethodPatchPlan{}, fmt.Errorf("%w: tiny method %s body (%d B) smaller than required stub (%d B)", ErrIncompatibleMetadata, info.FullName, origCodeSize, stubLen)
		}
		newPayload := make([]byte, totalLen)
		newPayload[0] = byte((stubLen << 2) | 0x02)
		copy(newPayload[1:], stub)
		return MethodPatchPlan{
			Method:           info,
			HeaderKind:       "Tiny",
			OrigCodeSize:     origCodeSize,
			ReturnLabel:      retLabel,
			ExpectedOrig:     origSlice,
			PatchBytes:       newPayload,
			IsAlreadyPatched: false,
		}, nil

	case 0x03: // CorILMethod_FatFormat
		if info.FileOffset+12 > info.SecEnd {
			return MethodPatchPlan{}, fmt.Errorf("%w: fat method %s header truncated at 0x%X", ErrIncompatibleMetadata, info.FullName, info.FileOffset)
		}
		var hdr [12]byte
		if err := ReadAtExactInto(r, size, info.FileOffset, hdr[:]); err != nil {
			return MethodPatchPlan{}, err
		}
		flagsAndSize := binary.LittleEndian.Uint16(hdr[0:2])
		maxStack := binary.LittleEndian.Uint16(hdr[2:4])
		origCodeSize := binary.LittleEndian.Uint32(hdr[4:8])
		hdrDwords := flagsAndSize >> 12
		if hdrDwords != 3 {
			return MethodPatchPlan{}, fmt.Errorf("%w: fat method %s unexpected header dwords %d", ErrIncompatibleMetadata, info.FullName, hdrDwords)
		}
		flags := flagsAndSize & 0x0FFF
		totalLen := 12 + int64(origCodeSize)
		if info.FileOffset+totalLen > info.SecEnd || totalLen > maxCLIStreamBytes {
			return MethodPatchPlan{}, fmt.Errorf("%w: fat method %s body (%d B) exceeds section bounds", ErrIncompatibleMetadata, info.FullName, origCodeSize)
		}
		origSlice, err := ReadAtExact(r, size, info.FileOffset, int(totalLen))
		if err != nil {
			return MethodPatchPlan{}, err
		}
		body := origSlice[12:]
		hasMoreSects := (flags & 0x0008) != 0
		if !hasMoreSects && maxStack >= reqStack && int(origCodeSize) >= stubLen && bytes.Equal(body[:stubLen], stub) && allZeroBytes(body[stubLen:]) {
			return MethodPatchPlan{
				Method:           info,
				HeaderKind:       "Fat",
				OrigCodeSize:     origCodeSize,
				ReturnLabel:      retLabel,
				ExpectedOrig:     origSlice,
				PatchBytes:       origSlice,
				IsAlreadyPatched: true,
			}, nil
		}
		if int(origCodeSize) < stubLen {
			return MethodPatchPlan{}, fmt.Errorf("%w: fat method %s body (%d B) smaller than required stub (%d B)", ErrIncompatibleMetadata, info.FullName, origCodeSize, stubLen)
		}

		newFlags := flags &^ (0x0008 | 0x0010)
		newMaxStack := maxStack
		if reqStack > newMaxStack {
			newMaxStack = reqStack
		}
		newPayload := make([]byte, len(origSlice))
		binary.LittleEndian.PutUint16(newPayload[0:2], (hdrDwords<<12)|newFlags)
		binary.LittleEndian.PutUint16(newPayload[2:4], newMaxStack)
		binary.LittleEndian.PutUint32(newPayload[4:8], uint32(stubLen))
		binary.LittleEndian.PutUint32(newPayload[8:12], 0)
		copy(newPayload[12:], stub)
		return MethodPatchPlan{
			Method:           info,
			HeaderKind:       "Fat",
			OrigCodeSize:     origCodeSize,
			ReturnLabel:      retLabel,
			ExpectedOrig:     origSlice,
			PatchBytes:       newPayload,
			IsAlreadyPatched: false,
		}, nil
	}

	return MethodPatchPlan{}, fmt.Errorf("%w: unrecognized CIL method header format bits 0x%02X for %s", ErrIncompatibleMetadata, formatBits, info.FullName)
}

func allZeroBytes(b []byte) bool {
	for _, v := range b {
		if v != 0 {
			return false
		}
	}
	return true
}
