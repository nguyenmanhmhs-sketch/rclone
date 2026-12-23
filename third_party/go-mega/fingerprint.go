package mega

import (
	"crypto/cipher"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"sync"
	"time"
)

const (
	fpCRCBytes          = 16
	fpCRCCount          = 4
	fpMaxFull           = 8192
	fpBlockBytes        = 64 // 4 * sizeof(crc) = 4 * 16
	fpBlocks            = fpMaxFull / (fpBlockBytes * fpCRCCount)
	fpWindowCount       = fpCRCCount * fpBlocks
	fpSingleGetMaxBytes = 4 << 20 // download <= 4 MiB in one HTTP GET instead of 128 sparse requests
)

// FingerprintRange describes a byte window [Offset, Offset+Length) needed to
// compute a MEGA FileFingerprint for a file of a given size.
type FingerprintRange struct {
	Offset int64
	Length int
}

// computeSparseOffset64 mirrors meganz/sdk FileFingerprint::computeSparseOffset64.
func computeSparseOffset64(size int64, lane, block int) int64 {
	sz := uint64(size)
	idx := uint64(lane)*uint64(fpBlocks) + uint64(block)
	denom := uint64(fpCRCCount)*uint64(fpBlocks) - 1
	clampMax := sz - uint64(fpBlockBytes)
	off := (clampMax * idx) / denom
	if off > clampMax {
		off = clampMax
	}
	return int64(off)
}

// FingerprintSparseRanges returns the 128 byte windows used for files larger than fpMaxFull.
func FingerprintSparseRanges(size int64) []FingerprintRange {
	if size <= fpMaxFull {
		if size <= 0 {
			return nil
		}
		return []FingerprintRange{{Offset: 0, Length: int(size)}}
	}
	ranges := make([]FingerprintRange, 0, fpWindowCount)
	for i := range fpCRCCount {
		for j := range fpBlocks {
			ranges = append(ranges, FingerprintRange{
				Offset: computeSparseOffset64(size, i, j),
				Length: fpBlockBytes,
			})
		}
	}
	return ranges
}

// serialize64 encodes a uint64 using MEGA's variable-length little-endian format
// (meganz/sdk Serialize64::serialize).
func serialize64(dst []byte, value uint64) int {
	var n byte
	for value != 0 {
		n++
		dst[n] = byte(value)
		value >>= 8
	}
	dst[0] = n
	return int(n) + 1
}

// unserialize64 decodes MEGA's variable-length little-endian uint64.
func unserialize64(src []byte) (uint64, int, error) {
	if len(src) == 0 {
		return 0, 0, errors.New("serialize64: empty input")
	}
	n := int(src[0])
	if n > 8 || n >= len(src) {
		return 0, 0, fmt.Errorf("serialize64: invalid length %d (have %d)", n, len(src))
	}
	var val uint64
	for i := n; i >= 1; i-- {
		val = (val << 8) | uint64(src[i])
	}
	return val, n + 1, nil
}

// EncodeFingerprint serializes a 16-byte MEGA CRC and unix mtime into the base64url "c" attribute.
func EncodeFingerprint(crc [fpCRCBytes]byte, mtime int64) string {
	var buf [fpCRCBytes + 1 + 8]byte
	copy(buf[:fpCRCBytes], crc[:])
	n := serialize64(buf[fpCRCBytes:], uint64(mtime))
	return base64urlencode(buf[:fpCRCBytes+n])
}

// DecodeFingerprint decodes a base64url MEGA "c" attribute into its 16-byte CRC and unix mtime.
func DecodeFingerprint(encoded string) ([fpCRCBytes]byte, int64, error) {
	var crc [fpCRCBytes]byte
	raw, err := base64urldecode(encoded)
	if err != nil {
		return crc, 0, err
	}
	if len(raw) < fpCRCBytes+1 {
		return crc, 0, errors.New("fingerprint too short")
	}
	mtime, _, err := unserialize64(raw[fpCRCBytes:])
	if err != nil {
		return crc, 0, err
	}
	copy(crc[:], raw[:fpCRCBytes])
	return crc, int64(mtime), nil
}

// fingerprintCollector computes a MEGA FileFingerprint incrementally in fixed <= 8 KB memory.
type fingerprintCollector struct {
	mu      sync.Mutex
	size    int64
	fullBuf []byte                        // allocated only when size <= fpMaxFull
	windows [fpWindowCount][fpBlockBytes]byte
	ranges  []FingerprintRange
}

func newFingerprintCollector(size int64) *fingerprintCollector {
	fc := &fingerprintCollector{size: size}
	if size > 0 && size <= fpMaxFull {
		fc.fullBuf = make([]byte, size)
	} else if size > fpMaxFull {
		fc.ranges = FingerprintSparseRanges(size)
	}
	return fc
}

// WriteAt copies any overlapping bytes from chunk (starting at pos) into the collector buffers.
// Safe to call out of order across chunks.
func (fc *fingerprintCollector) WriteAt(pos int64, chunk []byte) {
	if fc == nil || len(chunk) == 0 || fc.size <= 0 {
		return
	}
	fc.mu.Lock()
	defer fc.mu.Unlock()

	chunkEnd := pos + int64(len(chunk))
	if fc.size <= fpMaxFull {
		start := max(pos, 0)
		end := min(chunkEnd, fc.size)
		if start < end {
			copy(fc.fullBuf[start:end], chunk[start-pos:end-pos])
		}
		return
	}

	for idx, r := range fc.ranges {
		rEnd := r.Offset + int64(r.Length)
		start := max(pos, r.Offset)
		end := min(chunkEnd, rEnd)
		if start < end {
			copy(fc.windows[idx][start-r.Offset:end-r.Offset], chunk[start-pos:end-pos])
		}
	}
}

// SetWindow populates one sparse window (0..127) directly for files larger than fpMaxFull.
func (fc *fingerprintCollector) SetWindow(idx int, data []byte) {
	if fc == nil || idx < 0 || idx >= fpWindowCount {
		return
	}
	fc.mu.Lock()
	copy(fc.windows[idx][:], data)
	fc.mu.Unlock()
}

// CRC computes the 16-byte MEGA fingerprint CRC.
func (fc *fingerprintCollector) CRC() [fpCRCBytes]byte {
	fc.mu.Lock()
	defer fc.mu.Unlock()

	var out [fpCRCBytes]byte
	if fc.size <= 0 {
		return out
	}
	if fc.size <= fpCRCBytes {
		copy(out[:], fc.fullBuf)
		return out
	}
	if fc.size <= fpMaxFull {
		sz := int(fc.size)
		for i := range fpCRCCount {
			begin := (i * sz) / fpCRCCount
			end := ((i + 1) * sz) / fpCRCCount
			c := crc32.ChecksumIEEE(fc.fullBuf[begin:end])
			binary.BigEndian.PutUint32(out[i*4:i*4+4], c)
		}
		return out
	}
	for i := range fpCRCCount {
		h := crc32.NewIEEE()
		for j := range fpBlocks {
			idx := i*fpBlocks + j
			_, _ = h.Write(fc.windows[idx][:])
		}
		binary.BigEndian.PutUint32(out[i*4:i*4+4], h.Sum32())
	}
	return out
}

// Finalize encodes the collected CRC and modTime into the MEGA "c" attribute string.
func (fc *fingerprintCollector) Finalize(modTime time.Time) string {
	var mtime int64
	if !modTime.IsZero() {
		if ts := modTime.Unix(); ts > 0 {
			mtime = ts
		}
	}
	return EncodeFingerprint(fc.CRC(), mtime)
}

// ComputeFingerprint computes a MEGA "c" attribute string directly from an in-memory slice.
func ComputeFingerprint(data []byte, modTime time.Time) string {
	fc := newFingerprintCollector(int64(len(data)))
	fc.WriteAt(0, data)
	return fc.Finalize(modTime)
}

// ReadSparseRange downloads and AES-CTR-decrypts [offset, offset+length) from an open Download.
// It aligns the HTTP byte range to 16-byte AES block boundaries.
func (d *Download) ReadSparseRange(offset int64, length int) ([]byte, error) {
	if offset < 0 || length <= 0 || offset+int64(length) > d.src.size {
		return nil, EARGS
	}
	alignedStart := offset &^ 15
	end := offset + int64(length)
	alignedEnd := (end + 15) &^ 15
	if alignedEnd > d.src.size {
		alignedEnd = d.src.size
	}
	wantLen := int(alignedEnd - alignedStart)
	chunkURL := fmt.Sprintf("%s/%d-%d", d.resourceUrl, alignedStart, alignedEnd-1)

	var resp *http.Response
	var err error
	sleepTime := minSleepTime
	for retry := 0; retry < d.m.retries+1; retry++ {
		resp, err = d.m.client.Get(chunkURL)
		if err == nil {
			if resp.StatusCode == http.StatusOK {
				break
			}
			err = errors.New("Http Status: " + resp.Status)
			_ = resp.Body.Close()
		}
		d.m.debugf("%s: Retry sparse read %d/%d: %v", d.src.name, retry, d.m.retries, err)
		backOffSleep(&sleepTime)
	}
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, errors.New("retries exceeded")
	}
	buf, err := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if err != nil {
		return nil, err
	}
	if closeErr != nil {
		return nil, closeErr
	}
	if len(buf) != wantLen {
		return nil, fmt.Errorf("wrong size for sparse range: got %d want %d", len(buf), wantLen)
	}

	ctrIV, err := bytes_to_a32(d.src.meta.iv)
	if err != nil {
		return nil, err
	}
	ctrIV[2] = uint32(uint64(alignedStart) / 0x1000000000)
	ctrIV[3] = uint32(alignedStart / 0x10)
	bCtrIV, err := a32_to_bytes(ctrIV)
	if err != nil {
		return nil, err
	}
	// Decrypt aligned range with AES-128-CTR.
	dec := make([]byte, len(buf))
	copy(dec, buf)
	cipher.NewCTR(d.aes_block, bCtrIV).XORKeyStream(dec, dec)

	relStart := int(offset - alignedStart)
	return dec[relStart : relStart+length], nil
}

// ComputeNodeFingerprint computes a MEGA "c" attribute for an existing cloud file node.
// Files <= 4 MiB are fetched in one HTTP GET; larger files fetch the 128 sparse 64-byte windows concurrently.
func (m *Mega) ComputeNodeFingerprint(src *Node) (string, error) {
	if src == nil || src.GetType() != FILE {
		return "", EARGS
	}
	size := src.GetSize()
	if size <= 0 {
		return EncodeFingerprint([fpCRCBytes]byte{}, max(src.GetTimeStamp().Unix(), 0)), nil
	}
	d, err := m.NewDownload(src)
	if err != nil {
		return "", err
	}
	fc := newFingerprintCollector(size)
	if size <= fpSingleGetMaxBytes {
		data, err := d.ReadSparseRange(0, int(size))
		if err != nil {
			return "", err
		}
		fc.WriteAt(0, data)
	} else {
		const workers = 8
		jobs := make(chan int, len(fc.ranges))
		for idx := range fc.ranges {
			jobs <- idx
		}
		close(jobs)
		var (
			wg       sync.WaitGroup
			firstErr error
			errMu    sync.Mutex
		)
		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for idx := range jobs {
					errMu.Lock()
					failed := firstErr != nil
					errMu.Unlock()
					if failed {
						return
					}
					r := fc.ranges[idx]
					data, rErr := d.ReadSparseRange(r.Offset, r.Length)
					if rErr != nil {
						errMu.Lock()
						if firstErr == nil {
							firstErr = rErr
						}
						errMu.Unlock()
						return
					}
					fc.SetWindow(idx, data)
				}
			}()
		}
		wg.Wait()
		if firstErr != nil {
			return "", firstErr
		}
	}
	return fc.Finalize(src.GetTimeStamp()), nil
}

// MarshalJSON serializes FileAttr while preserving unknown fields stored in Extra.
func (a FileAttr) MarshalJSON() ([]byte, error) {
	m := make(map[string]json.RawMessage, len(a.Extra)+2)
	for k, v := range a.Extra {
		if k == "n" || k == "c" {
			continue
		}
		m[k] = v
	}
	nameRaw, err := json.Marshal(a.Name)
	if err != nil {
		return nil, err
	}
	m["n"] = nameRaw
	if a.Fingerprint != "" {
		fpRaw, err := json.Marshal(a.Fingerprint)
		if err != nil {
			return nil, err
		}
		m["c"] = fpRaw
	}
	return json.Marshal(m)
}

// UnmarshalJSON parses FileAttr and keeps unknown keys in Extra.
func (a *FileAttr) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	a.Name = ""
	a.Fingerprint = ""
	a.Extra = nil
	for k, v := range raw {
		switch k {
		case "n":
			if err := json.Unmarshal(v, &a.Name); err != nil {
				return err
			}
		case "c":
			if err := json.Unmarshal(v, &a.Fingerprint); err != nil {
				return err
			}
		default:
			if a.Extra == nil {
				a.Extra = make(map[string]json.RawMessage)
			}
			cp := make(json.RawMessage, len(v))
			copy(cp, v)
			a.Extra[k] = cp
		}
	}
	return nil
}

func cloneFileAttr(a FileAttr) FileAttr {
	out := FileAttr{
		Name:        a.Name,
		Fingerprint: a.Fingerprint,
	}
	if len(a.Extra) > 0 {
		out.Extra = make(map[string]json.RawMessage, len(a.Extra))
		for k, v := range a.Extra {
			cp := make(json.RawMessage, len(v))
			copy(cp, v)
			out.Extra[k] = cp
		}
	}
	return out
}
