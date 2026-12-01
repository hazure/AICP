package unmosaic_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"testing"

	"github.com/hazure/aicp/internal/modules/unmosaic"
	"github.com/hazure/aicp/internal/patcher"
)

func buildTinyTestDLL(is64 bool, specs []struct {
	ns       string
	tname    string
	mname    string
	retElem  byte
	hdrKind  string
	body     []byte
	fatFlags uint16
}) []byte {
	const (
		textVA     uint32 = 0x2000
		textRawPtr uint32 = 0x0200
	)
	ilBlob := make([]byte, 0x50)
	rvas := make([]uint32, len(specs))
	for i, s := range specs {
		for len(ilBlob)%4 != 0 {
			ilBlob = append(ilBlob, 0)
		}
		rvas[i] = textVA + uint32(len(ilBlob))
		if s.hdrKind == "Fat" {
			hdr := make([]byte, 12)
			binary.LittleEndian.PutUint16(hdr[0:2], (3<<12)|(s.fatFlags&0x0FFF))
			binary.LittleEndian.PutUint16(hdr[2:4], 4)
			binary.LittleEndian.PutUint32(hdr[4:8], uint32(len(s.body)))
			binary.LittleEndian.PutUint32(hdr[8:12], 0x11000001)
			ilBlob = append(ilBlob, hdr...)
			ilBlob = append(ilBlob, s.body...)
		} else {
			ilBlob = append(ilBlob, byte((len(s.body)<<2)|0x02))
			ilBlob = append(ilBlob, s.body...)
		}
	}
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
	blobHeap := []byte{0}
	addSig := func(retElem byte) uint16 {
		idx := uint16(len(blobHeap))
		blobHeap = append(blobHeap, 3, 0x20, 0x00, retElem)
		return idx
	}
	guidHeap := make([]byte, 16)
	modIdx := addStr("Sample.dll")
	globIdx := addStr("<Module>")

	validMask := uint64((1 << 0x00) | (1 << 0x02) | (1 << 0x06))
	tilde := make([]byte, 24+12)
	tilde[4] = 2
	tilde[7] = 1
	binary.LittleEndian.PutUint64(tilde[8:16], validMask)
	binary.LittleEndian.PutUint32(tilde[24:28], 1)
	binary.LittleEndian.PutUint32(tilde[28:32], uint32(1+len(specs)))
	binary.LittleEndian.PutUint32(tilde[32:36], uint32(len(specs)))

	modRow := make([]byte, 10)
	binary.LittleEndian.PutUint16(modRow[2:4], modIdx)
	binary.LittleEndian.PutUint16(modRow[4:6], 1)
	tilde = append(tilde, modRow...)

	t0 := make([]byte, 14)
	binary.LittleEndian.PutUint16(t0[4:6], globIdx)
	binary.LittleEndian.PutUint16(t0[10:12], 1)
	binary.LittleEndian.PutUint16(t0[12:14], 1)
	tilde = append(tilde, t0...)

	for i, s := range specs {
		row := make([]byte, 14)
		binary.LittleEndian.PutUint32(row[0:4], 0x00100001)
		binary.LittleEndian.PutUint16(row[4:6], addStr(s.tname))
		binary.LittleEndian.PutUint16(row[6:8], addStr(s.ns))
		binary.LittleEndian.PutUint16(row[10:12], 1)
		binary.LittleEndian.PutUint16(row[12:14], uint16(i+1))
		tilde = append(tilde, row...)
	}
	for i, s := range specs {
		row := make([]byte, 14)
		binary.LittleEndian.PutUint32(row[0:4], rvas[i])
		binary.LittleEndian.PutUint16(row[6:8], 0x0006)
		binary.LittleEndian.PutUint16(row[8:10], addStr(s.mname))
		binary.LittleEndian.PutUint16(row[10:12], addSig(s.retElem))
		binary.LittleEndian.PutUint16(row[12:14], 1)
		tilde = append(tilde, row...)
	}

	pad4 := func(b []byte) []byte {
		for len(b)%4 != 0 {
			b = append(b, 0)
		}
		return b
	}
	tilde = pad4(tilde)
	stringsHeap = pad4(stringsHeap)
	blobHeap = pad4(blobHeap)

	verStr := append([]byte("v4.0.30319"), 0, 0)
	streams := []struct {
		name string
		data []byte
	}{
		{"#~", tilde},
		{"#Strings", stringsHeap},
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

func TestUnmosaicMalformedAndReturnTypes(t *testing.T) {
	ctx := context.Background()
	malformed := [][]byte{
		{},
		[]byte("MZ\x00\x00"),
		make([]byte, 4096),
	}
	for i, blob := range malformed {
		if _, err := unmosaic.ScanReader(ctx, bytes.NewReader(blob), int64(len(blob)), unmosaic.Options{}); !errors.Is(err, patcher.ErrIncompatibleVersion) {
			t.Fatalf("malformed[%d]: expected ErrIncompatibleVersion, got %v", i, err)
		}
	}

	body := append(make([]byte, 20), 0x2A)
	dll := buildTinyTestDLL(true, []struct {
		ns       string
		tname    string
		mname    string
		retElem  byte
		hdrKind  string
		body     []byte
		fatFlags uint16
	}{
		{ns: "nel", tname: "T", mname: "FnDrawMosaic", retElem: 0x01, hdrKind: "Fat", body: body, fatFlags: 0x001B},
		{ns: "nel", tname: "T2", mname: "FnDrawMosaicStr", retElem: 0x0E, hdrKind: "Tiny", body: []byte{0x00, 0x00, 0x00, 0x2A}},
	})

	scanVoid, err := unmosaic.ScanReader(ctx, bytes.NewReader(dll), int64(len(dll)), unmosaic.Options{MethodName: "FnDrawMosaic"})
	if err != nil || len(scanVoid.Plans) != 1 || !bytes.Equal(scanVoid.Plans[0].PatchBytes[12:13], []byte{0x2A}) {
		t.Fatalf("unexpected void scan: res=%+v err=%v", scanVoid, err)
	}
	flagsAfter := binary.LittleEndian.Uint16(scanVoid.Plans[0].PatchBytes[0:2])
	if flagsAfter&0x0018 != 0 {
		t.Fatalf("expected MoreSects and InitLocals cleared, got flags 0x%04X", flagsAfter)
	}

	scanStr, err := unmosaic.ScanReader(ctx, bytes.NewReader(dll), int64(len(dll)), unmosaic.Options{MethodName: "FnDrawMosaicStr"})
	if err != nil || len(scanStr.Plans) != 1 || !bytes.Equal(scanStr.Plans[0].PatchBytes[1:3], []byte{0x14, 0x2A}) {
		t.Fatalf("unexpected string/ref scan: res=%+v err=%v", scanStr, err)
	}
}
