// Code synced from shared/src/wow by scripts/sync.sh. DO NOT EDIT.

// Package wow encodes and decodes the WoW 3.3.5a (build 12340) world packets
// used by the core modules. Layouts follow the AzerothCore server source.
package wow

import (
	"encoding/binary"
	"errors"
	"math"
)

// ErrShort reports a read past the end of a packet.
var ErrShort = errors.New("wow: packet truncated")

// Reader decodes little-endian fields. The first failure is sticky: later reads
// return zero values and Err reports it, so parsers check Err once at the end.
type Reader struct {
	b   []byte
	off int
	err error
}

// NewReader returns a Reader over b.
func NewReader(b []byte) *Reader { return &Reader{b: b} }

// Err returns the first read failure.
func (r *Reader) Err() error { return r.err }

// Len returns the number of unread bytes.
func (r *Reader) Len() int {
	if r.err != nil {
		return 0
	}
	return len(r.b) - r.off
}

func (r *Reader) fail(err error) {
	if r.err == nil {
		r.err, r.off = err, len(r.b)
	}
}

func (r *Reader) take(n int) []byte {
	if r.err != nil {
		return nil
	}
	if n < 0 || len(r.b)-r.off < n {
		r.fail(ErrShort)
		return nil
	}
	p := r.b[r.off : r.off+n]
	r.off += n
	return p
}

func (r *Reader) U8() uint8 {
	if p := r.take(1); p != nil {
		return p[0]
	}
	return 0
}

func (r *Reader) U16() uint16 {
	if p := r.take(2); p != nil {
		return binary.LittleEndian.Uint16(p)
	}
	return 0
}

func (r *Reader) U32() uint32 {
	if p := r.take(4); p != nil {
		return binary.LittleEndian.Uint32(p)
	}
	return 0
}

func (r *Reader) U64() uint64 {
	if p := r.take(8); p != nil {
		return binary.LittleEndian.Uint64(p)
	}
	return 0
}

func (r *Reader) I32() int32         { return int32(r.U32()) }
func (r *Reader) F32() float32       { return math.Float32frombits(r.U32()) }
func (r *Reader) Vec3() Vec3         { return Vec3{r.F32(), r.F32(), r.F32()} }
func (r *Reader) Skip(n int)         { r.take(n) }
func (r *Reader) Bytes(n int) []byte { return r.take(n) }

// CString reads a NUL-terminated string.
func (r *Reader) CString() string {
	if r.err != nil {
		return ""
	}
	for i := r.off; i < len(r.b); i++ {
		if r.b[i] == 0 {
			s := string(r.b[r.off:i])
			r.off = i + 1
			return s
		}
	}
	r.fail(ErrShort)
	return ""
}

// PackedGUID reads a mask byte followed by the GUID's non-zero bytes.
func (r *Reader) PackedGUID() uint64 {
	mask := r.U8()
	var g uint64
	for i := 0; i < 8; i++ {
		if mask&(1<<i) != 0 {
			g |= uint64(r.U8()) << (8 * i)
		}
	}
	return g
}

// Writer encodes little-endian fields.
type Writer struct{ b []byte }

// NewWriter returns a Writer with capacity n.
func NewWriter(n int) *Writer { return &Writer{b: make([]byte, 0, n)} }

func (w *Writer) Bytes() []byte { return w.b }
func (w *Writer) U8(v uint8)    { w.b = append(w.b, v) }
func (w *Writer) U16(v uint16)  { w.b = binary.LittleEndian.AppendUint16(w.b, v) }
func (w *Writer) U32(v uint32)  { w.b = binary.LittleEndian.AppendUint32(w.b, v) }
func (w *Writer) U64(v uint64)  { w.b = binary.LittleEndian.AppendUint64(w.b, v) }
func (w *Writer) I32(v int32)   { w.U32(uint32(v)) }
func (w *Writer) F32(v float32) { w.U32(math.Float32bits(v)) }
func (w *Writer) Raw(p []byte)  { w.b = append(w.b, p...) }
func (w *Writer) CString(s string) {
	w.b = append(w.b, s...)
	w.b = append(w.b, 0)
}

func (w *Writer) Vec3(v Vec3) {
	w.F32(v.X)
	w.F32(v.Y)
	w.F32(v.Z)
}

// PackedGUID writes a mask byte followed by the GUID's non-zero bytes.
func (w *Writer) PackedGUID(g uint64) {
	pos := len(w.b)
	w.b = append(w.b, 0)
	var mask byte
	for i := 0; i < 8; i++ {
		if v := byte(g >> (8 * i)); v != 0 {
			mask |= 1 << i
			w.b = append(w.b, v)
		}
	}
	w.b[pos] = mask
}
