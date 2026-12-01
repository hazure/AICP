package patcher_test

import (
	"encoding/binary"
	"unicode/utf16"
)

type synthMethodSpec struct {
	Namespace   string
	TypeName    string
	MethodName  string
	RetElem     byte
	HeaderKind  string // "Tiny", "Fat", "None"
	ImplFlags   uint16
	Flags       uint16
	ILBody      []byte
	FatFlags    uint16
	FatMaxStack uint16
	FatLocalTok uint32
}

func buildSyntheticDotNetDLL(is64 bool, specs []synthMethodSpec, userStrings ...string) []byte {
	const (
		textVA     uint32 = 0x2000
		textRawPtr uint32 = 0x0200
	)
	clrRVA := textVA

	ilBlob := make([]byte, 0x50) // 72-byte CLR header placeholder + padding
	methodRVAs := make([]uint32, len(specs))

	for i, spec := range specs {
		kind := spec.HeaderKind
		if kind == "" {
			kind = "Tiny"
		}
		if kind == "None" {
			methodRVAs[i] = 0
			continue
		}
		for len(ilBlob)%4 != 0 {
			ilBlob = append(ilBlob, 0)
		}
		methodRVAs[i] = textVA + uint32(len(ilBlob))

		switch kind {
		case "Tiny":
			ilBlob = append(ilBlob, byte((len(spec.ILBody)<<2)|0x02))
			ilBlob = append(ilBlob, spec.ILBody...)
		case "Fat":
			fatFlags := spec.FatFlags
			if fatFlags == 0 {
				fatFlags = 0x0013
			}
			maxStack := spec.FatMaxStack
			if maxStack == 0 {
				maxStack = 4
			}
			localTok := spec.FatLocalTok
			if localTok == 0 {
				localTok = 0x11000001
			}
			hdr := make([]byte, 12)
			binary.LittleEndian.PutUint16(hdr[0:2], (3<<12)|(fatFlags&0x0FFF))
			binary.LittleEndian.PutUint16(hdr[2:4], maxStack)
			binary.LittleEndian.PutUint32(hdr[4:8], uint32(len(spec.ILBody)))
			binary.LittleEndian.PutUint32(hdr[8:12], localTok)
			ilBlob = append(ilBlob, hdr...)
			ilBlob = append(ilBlob, spec.ILBody...)
			if fatFlags&0x0008 != 0 {
				for len(ilBlob)%4 != 0 {
					ilBlob = append(ilBlob, 0)
				}
				ilBlob = append(ilBlob, 0x01, 0x10, 0x00, 0x00)
				ilBlob = append(ilBlob, make([]byte, 12)...)
			}
		}
	}
	for len(ilBlob)%4 != 0 {
		ilBlob = append(ilBlob, 0)
	}

	stringsHeap := []byte{0}
	strCache := map[string]uint16{"": 0}
	addStr := func(s string) uint16 {
		if idx, ok := strCache[s]; ok {
			return idx
		}
		idx := uint16(len(stringsHeap))
		stringsHeap = append(stringsHeap, []byte(s)...)
		stringsHeap = append(stringsHeap, 0)
		strCache[s] = idx
		return idx
	}

	blobHeap := []byte{0}
	addMethodSig := func(retElem byte) uint16 {
		if retElem == 0 {
			retElem = 0x02
		}
		idx := uint16(len(blobHeap))
		blobHeap = append(blobHeap, 3, 0x20, 0x00, retElem)
		return idx
	}

	usHeap := []byte{0}
	for _, s := range userStrings {
		u16 := utf16.Encode([]rune(s))
		raw := make([]byte, len(u16)*2+1)
		for idx, ch := range u16 {
			binary.LittleEndian.PutUint16(raw[idx*2:], ch)
		}
		raw[len(raw)-1] = 0x01
		bLen := len(raw)
		if bLen <= 0x7F {
			usHeap = append(usHeap, byte(bLen))
		} else {
			usHeap = append(usHeap, byte(0x80|(bLen>>8)), byte(bLen&0xFF))
		}
		usHeap = append(usHeap, raw...)
	}

	guidHeap := make([]byte, 16)
	for i := range guidHeap {
		guidHeap[i] = 0x11
	}

	type typeGroup struct {
		ns    string
		tname string
		items []int
	}
	var groups []typeGroup
	for i, spec := range specs {
		tname := spec.TypeName
		if tname == "" {
			tname = "MockClass"
		}
		if len(groups) == 0 || groups[len(groups)-1].ns != spec.Namespace || groups[len(groups)-1].tname != tname {
			groups = append(groups, typeGroup{ns: spec.Namespace, tname: tname, items: []int{i}})
		} else {
			groups[len(groups)-1].items = append(groups[len(groups)-1].items, i)
		}
	}

	modNameIdx := addStr("Assembly-CSharp.dll")
	globalNameIdx := addStr("<Module>")

	type typedefRow struct {
		flags      uint32
		nameIdx    uint16
		nsIdx      uint16
		extends    uint16
		fieldList  uint16
		methodList uint16
	}
	type methoddefRow struct {
		rva       uint32
		implFlags uint16
		flags     uint16
		nameIdx   uint16
		sigIdx    uint16
		paramList uint16
	}

	typedefRows := []typedefRow{
		{flags: 0, nameIdx: globalNameIdx, nsIdx: 0, extends: 0, fieldList: 1, methodList: 1},
	}
	var methoddefRows []methoddefRow
	nextMethodRID := uint16(1)

	for _, g := range groups {
		typedefRows = append(typedefRows, typedefRow{
			flags:      0x00100001,
			nameIdx:    addStr(g.tname),
			nsIdx:      addStr(g.ns),
			extends:    0,
			fieldList:  1,
			methodList: nextMethodRID,
		})
		for _, specIdx := range g.items {
			spec := specs[specIdx]
			flags := spec.Flags
			if flags == 0 {
				flags = 0x0006
			}
			methoddefRows = append(methoddefRows, methoddefRow{
				rva:       methodRVAs[specIdx],
				implFlags: spec.ImplFlags,
				flags:     flags,
				nameIdx:   addStr(spec.MethodName),
				sigIdx:    addMethodSig(spec.RetElem),
				paramList: 1,
			})
			nextMethodRID++
		}
	}

	validMask := uint64((1 << 0x00) | (1 << 0x02) | (1 << 0x06))
	tilde := make([]byte, 24+12)
	tilde[4] = 2
	tilde[7] = 1
	binary.LittleEndian.PutUint64(tilde[8:16], validMask)
	binary.LittleEndian.PutUint32(tilde[24:28], 1)
	binary.LittleEndian.PutUint32(tilde[28:32], uint32(len(typedefRows)))
	binary.LittleEndian.PutUint32(tilde[32:36], uint32(len(methoddefRows)))

	// 0x00 Module (1 row)
	modRow := make([]byte, 10)
	binary.LittleEndian.PutUint16(modRow[2:4], modNameIdx)
	binary.LittleEndian.PutUint16(modRow[4:6], 1)
	tilde = append(tilde, modRow...)

	for _, r := range typedefRows {
		row := make([]byte, 14)
		binary.LittleEndian.PutUint32(row[0:4], r.flags)
		binary.LittleEndian.PutUint16(row[4:6], r.nameIdx)
		binary.LittleEndian.PutUint16(row[6:8], r.nsIdx)
		binary.LittleEndian.PutUint16(row[8:10], r.extends)
		binary.LittleEndian.PutUint16(row[10:12], r.fieldList)
		binary.LittleEndian.PutUint16(row[12:14], r.methodList)
		tilde = append(tilde, row...)
	}
	for _, r := range methoddefRows {
		row := make([]byte, 14)
		binary.LittleEndian.PutUint32(row[0:4], r.rva)
		binary.LittleEndian.PutUint16(row[4:6], r.implFlags)
		binary.LittleEndian.PutUint16(row[6:8], r.flags)
		binary.LittleEndian.PutUint16(row[8:10], r.nameIdx)
		binary.LittleEndian.PutUint16(row[10:12], r.sigIdx)
		binary.LittleEndian.PutUint16(row[12:14], r.paramList)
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
	usHeap = pad4(usHeap)

	verStr := append([]byte("v4.0.30319"), 0, 0)
	type streamDef struct {
		name string
		data []byte
	}
	streamDefs := []streamDef{
		{"#~", tilde},
		{"#Strings", stringsHeap},
		{"#US", usHeap},
		{"#GUID", guidHeap},
		{"#Blob", blobHeap},
	}

	hdrSz := 16 + len(verStr) + 4
	for _, s := range streamDefs {
		nlen := len(s.name) + 1
		hdrSz += 8 + ((nlen + 3) & ^3)
	}

	metaBlob := make([]byte, 16)
	binary.LittleEndian.PutUint32(metaBlob[0:4], 0x424A5342)
	binary.LittleEndian.PutUint16(metaBlob[4:6], 1)
	binary.LittleEndian.PutUint16(metaBlob[6:8], 1)
	binary.LittleEndian.PutUint32(metaBlob[12:16], uint32(len(verStr)))
	metaBlob = append(metaBlob, verStr...)

	numStreamsBuf := make([]byte, 4)
	binary.LittleEndian.PutUint16(numStreamsBuf[2:4], uint16(len(streamDefs)))
	metaBlob = append(metaBlob, numStreamsBuf...)

	curOff := uint32(hdrSz)
	for _, s := range streamDefs {
		sh := make([]byte, 8)
		binary.LittleEndian.PutUint32(sh[0:4], curOff)
		binary.LittleEndian.PutUint32(sh[4:8], uint32(len(s.data)))
		metaBlob = append(metaBlob, sh...)
		nb := append([]byte(s.name), 0)
		nb = pad4(nb)
		metaBlob = append(metaBlob, nb...)
		curOff += uint32(len(s.data))
	}
	for _, s := range streamDefs {
		metaBlob = append(metaBlob, s.data...)
	}

	metaRVA := textVA + uint32(len(ilBlob))
	ilBlob = append(ilBlob, metaBlob...)

	corHdr := make([]byte, 72)
	binary.LittleEndian.PutUint32(corHdr[0:4], 72)
	binary.LittleEndian.PutUint16(corHdr[4:6], 2)
	binary.LittleEndian.PutUint16(corHdr[6:8], 5)
	binary.LittleEndian.PutUint32(corHdr[8:12], metaRVA)
	binary.LittleEndian.PutUint32(corHdr[12:16], uint32(len(metaBlob)))
	binary.LittleEndian.PutUint32(corHdr[16:20], 1)
	copy(ilBlob[0:72], corHdr)

	textVSize := uint32(len(ilBlob))
	textRawSize := (textVSize + 0x1FF) & ^uint32(0x1FF)
	ilBlob = append(ilBlob, make([]byte, textRawSize-textVSize)...)

	peOff := 0x80
	optHdrSz := uint16(0xE0)
	machine := uint16(0x014C)
	magic := uint16(0x010B)
	numRVAOff := 92
	clrDirOff := 208
	if is64 {
		optHdrSz = 0xF0
		machine = 0x8664
		magic = 0x020B
		numRVAOff = 108
		clrDirOff = 224
	}

	headers := make([]byte, textRawPtr)
	headers[0], headers[1] = 'M', 'Z'
	binary.LittleEndian.PutUint32(headers[0x3C:0x40], uint32(peOff))
	copy(headers[peOff:peOff+4], "PE\x00\x00")
	binary.LittleEndian.PutUint16(headers[peOff+4:peOff+6], machine)
	binary.LittleEndian.PutUint16(headers[peOff+6:peOff+8], 1)
	binary.LittleEndian.PutUint16(headers[peOff+20:peOff+22], optHdrSz)
	binary.LittleEndian.PutUint16(headers[peOff+22:peOff+24], 0x2102)

	optOff := peOff + 0x18
	binary.LittleEndian.PutUint16(headers[optOff:optOff+2], magic)
	binary.LittleEndian.PutUint32(headers[optOff+numRVAOff:optOff+numRVAOff+4], 16)
	binary.LittleEndian.PutUint32(headers[optOff+clrDirOff:optOff+clrDirOff+4], clrRVA)
	binary.LittleEndian.PutUint32(headers[optOff+clrDirOff+4:optOff+clrDirOff+8], 72)

	secOff := optOff + int(optHdrSz)
	copy(headers[secOff:secOff+8], ".text\x00\x00\x00")
	binary.LittleEndian.PutUint32(headers[secOff+8:secOff+12], textVSize)
	binary.LittleEndian.PutUint32(headers[secOff+12:secOff+16], textVA)
	binary.LittleEndian.PutUint32(headers[secOff+16:secOff+20], textRawSize)
	binary.LittleEndian.PutUint32(headers[secOff+20:secOff+24], textRawPtr)
	binary.LittleEndian.PutUint32(headers[secOff+36:secOff+40], 0x60000020)

	return append(headers, ilBlob...)
}

func buildUnsafeAssemBlock(token uint32) []byte {
	// 06 2d 16 72 <token_le> 28 65 0a 00 0a 02 28 89 00 00 0a 28 af 01 00 0a 2a + trailing 0x28
	buf := make([]byte, 0, 26)
	buf = append(buf, 0x06, 0x2D, 0x16, 0x72)
	tok := make([]byte, 4)
	binary.LittleEndian.PutUint32(tok, token)
	buf = append(buf, tok...)
	buf = append(buf, 0x28, 0x65, 0x0A, 0x00, 0x0A, 0x02, 0x28, 0x89, 0x00, 0x00, 0x0A, 0x28, 0xAF, 0x01, 0x00, 0x0A, 0x2A, 0x28)
	return buf
}
