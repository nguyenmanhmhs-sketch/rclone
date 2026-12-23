package mega

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"
)

func TestSerialize64RoundTrip(t *testing.T) {
	cases := []uint64{0, 1, 127, 255, 256, 1700000000, 0x0102030405060708, ^uint64(0)}
	var buf [9]byte
	for _, want := range cases {
		n := serialize64(buf[:], want)
		if n < 1 || n > 9 {
			t.Fatalf("serialize64(%d): bad len %d", want, n)
		}
		got, consumed, err := unserialize64(buf[:n])
		if err != nil {
			t.Fatalf("unserialize64(%d): %v", want, err)
		}
		if got != want || consumed != n {
			t.Fatalf("roundtrip(%d): got (%d, %d), want (%d, %d)", want, got, consumed, want, n)
		}
	}
}

func TestFingerprintCollectorMatchesDirectAcrossChunkBoundaries(t *testing.T) {
	ts := time.Unix(1735000000, 0)
	sizes := []int{0, 1, 7, 16, 17, 100, 8191, 8192, 8193, 65536, 300000}
	for _, sz := range sizes {
		data := make([]byte, sz)
		for i := range data {
			data[i] = byte((i*37 + 13) & 0xff)
		}
		want := ComputeFingerprint(data, ts)
		crc, mtime, err := DecodeFingerprint(want)
		if err != nil {
			t.Fatalf("size=%d DecodeFingerprint(%q): %v", sz, want, err)
		}
		if mtime != ts.Unix() {
			t.Fatalf("size=%d mtime=%d want %d", sz, mtime, ts.Unix())
		}
		if sz == 0 && crc != ([fpCRCBytes]byte{}) {
			t.Fatalf("size=0 expected zero crc, got %x", crc)
		}

		// Feed chunks with odd sizes that straddle 64-byte windows and in reverse order.
		fc := newFingerprintCollector(int64(sz))
		type ch struct {
			off  int64
			data []byte
		}
		var chunks []ch
		for off := 0; off < sz; off += 137 {
			end := min(off+137, sz)
			chunks = append(chunks, ch{off: int64(off), data: data[off:end]})
		}
		for i := len(chunks) - 1; i >= 0; i-- {
			fc.WriteAt(chunks[i].off, chunks[i].data)
		}
		got := fc.Finalize(ts)
		if got != want {
			t.Fatalf("size=%d streaming mismatch:\n got=%s\nwant=%s", sz, got, want)
		}
	}
}

func TestFileAttrPreservesFingerprintAndExtra(t *testing.T) {
	key := bytes.Repeat([]byte{0x42}, 16)
	raw := `{"n":"report.xlsx","c":"AAAAAAAAAAAAAAAAAAAAAA","fav":1,"lbl":3,"e":"extra"}`
	var attr FileAttr
	if err := json.Unmarshal([]byte(raw), &attr); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if attr.Name != "report.xlsx" || attr.Fingerprint != "AAAAAAAAAAAAAAAAAAAAAA" {
		t.Fatalf("unexpected attr: %+v", attr)
	}
	enc, err := encryptAttr(key, attr)
	if err != nil {
		t.Fatalf("encryptAttr: %v", err)
	}
	dec, err := decryptAttr(key, enc)
	if err != nil {
		t.Fatalf("decryptAttr: %v", err)
	}
	if dec.Name != attr.Name || dec.Fingerprint != attr.Fingerprint {
		t.Fatalf("roundtrip mismatch: got %+v want %+v", dec, attr)
	}
	if string(dec.Extra["fav"]) != "1" || string(dec.Extra["lbl"]) != "3" {
		t.Fatalf("extra fields lost: %+v", dec.Extra)
	}
}
