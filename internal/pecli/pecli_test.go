package pecli

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestParseCLIMetadataRejectsMalformedAndTruncatedInputs(t *testing.T) {
	cases := []struct {
		name string
		data []byte
	}{
		{"empty", []byte{}},
		{"bad_magic", []byte("NOPE")},
		{"truncated_mz", make([]byte, 0x30)},
		{"oob_lfanew", func() []byte {
			b := make([]byte, 0x80)
			b[0] = 'M'
			b[1] = 'Z'
			b[0x3C] = 0xFF
			b[0x3D] = 0xFF
			return b
		}()},
	}
	for _, tc := range cases {
		r := bytes.NewReader(tc.data)
		if _, err := ParseCLIMetadata(r, int64(len(tc.data))); err == nil {
			t.Fatalf("case %s: expected error for malformed PE, got nil", tc.name)
		}
	}
}

func TestParseCLIMetadataAndLocateMethodsOnGoldenAssembly(t *testing.T) {
	goldenPath := filepath.Join("..", "..", "testdata", "golden", "unmosaic", "Assembly-CSharp_input.bin")
	raw, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatalf("read golden Assembly-CSharp.dll: %v", err)
	}
	r := bytes.NewReader(raw)
	size := int64(len(raw))
	meta, err := ParseCLIMetadata(r, size)
	if err != nil {
		t.Fatalf("ParseCLIMetadata failed on golden assembly: %v", err)
	}
	if len(meta.Sections) == 0 {
		t.Fatalf("expected non-empty PE sections")
	}
	methods, _, err := LocateMethodDefs(r, size, meta, "FnDrawMosaic", "")
	if err != nil {
		t.Fatalf("LocateMethodDefs failed: %v", err)
	}
	if len(methods) == 0 {
		t.Fatalf("expected to locate FnDrawMosaic in golden Assembly-CSharp.dll")
	}
	if _, _, ok := meta.RVAToOffsetAndLimit(methods[0].RVA, size); !ok {
		t.Fatalf("expected valid file offset for method RVA 0x%X", methods[0].RVA)
	}
}
