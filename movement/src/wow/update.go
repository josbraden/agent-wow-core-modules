// Code synced from shared/src/wow by scripts/sync.sh. DO NOT EDIT.

package wow

import (
	"bytes"
	"compress/zlib"
	"fmt"
	"io"
	"math"
	"math/bits"
	"sort"
)

// Update block types (OBJECT_UPDATE_TYPE).
const (
	UpdateValues     uint8 = 0
	UpdateMovement   uint8 = 1
	UpdateCreate     uint8 = 2
	UpdateCreate2    uint8 = 3
	UpdateOutOfRange uint8 = 4
	UpdateNear       uint8 = 5
)

// Update flags (OBJECT_UPDATE_FLAGS).
const (
	UpdateFlagSelf               uint16 = 0x0001
	UpdateFlagTransport          uint16 = 0x0002
	UpdateFlagHasTarget          uint16 = 0x0004
	UpdateFlagUnknown            uint16 = 0x0008
	UpdateFlagLowGUID            uint16 = 0x0010
	UpdateFlagLiving             uint16 = 0x0020
	UpdateFlagStationaryPosition uint16 = 0x0040
	UpdateFlagVehicle            uint16 = 0x0080
	UpdateFlagPosition           uint16 = 0x0100
	UpdateFlagRotation           uint16 = 0x0200
)

// Spline flags (Movement::MoveSplineFlag).
const (
	SplineParabolic   uint32 = 0x00000800
	SplineFlying      uint32 = 0x00002000
	SplineFinalPoint  uint32 = 0x00008000
	SplineFinalTarget uint32 = 0x00010000
	SplineFinalAngle  uint32 = 0x00020000
	SplineCatmullrom  uint32 = 0x00040000
	SplineCyclic      uint32 = 0x00080000
	SplineAnimation   uint32 = 0x00200000
)

const (
	maxBlocks       = 8192
	maxSplineNodes  = 1024
	maxUncompressed = 8 << 20
)

// Field is one update-field value.
type Field struct {
	Index uint16
	Value uint32
}

// SplineInfo is the active path in a living create block.
type SplineInfo struct {
	Flags      uint32
	TimePassed int32
	Duration   int32
	Points     []Vec3
	Final      Vec3
}

// MovementBlock is the movement part of create and movement blocks. Pos and O
// hold the position for every block kind; Info and Speeds only for living units.
type MovementBlock struct {
	Flags  uint16
	Info   MovementInfo
	Speeds [9]float32
	Spline *SplineInfo
	Pos    Vec3
	O      float32
	Target uint64
}

// Living reports whether the block carries unit movement.
func (m *MovementBlock) Living() bool { return m.Flags&UpdateFlagLiving != 0 }

// HasPosition reports whether the block carries a world position.
func (m *MovementBlock) HasPosition() bool {
	return m.Flags&(UpdateFlagLiving|UpdateFlagPosition|UpdateFlagStationaryPosition) != 0
}

// Block is one parsed SMSG_UPDATE_OBJECT block.
type Block struct {
	Type     uint8
	GUID     uint64
	TypeID   uint8
	Movement *MovementBlock
	Values   []Field
	GUIDs    []uint64
}

// ParseUpdate decodes an SMSG_UPDATE_OBJECT payload (UpdateData::BuildPacket).
// On a malformed block it returns the blocks decoded before it and an error.
func ParseUpdate(p []byte) ([]Block, error) {
	r := NewReader(p)
	count := r.U32()
	if err := r.Err(); err != nil {
		return nil, err
	}
	if count > maxBlocks {
		return nil, fmt.Errorf("wow: %d update blocks exceeds limit", count)
	}
	blocks := make([]Block, 0, count)
	for i := uint32(0); i < count; i++ {
		b := Block{Type: r.U8()}
		switch b.Type {
		case UpdateValues:
			b.GUID = r.PackedGUID()
			b.Values = readValues(r)
		case UpdateMovement:
			b.GUID = r.PackedGUID()
			b.Movement = readMovementBlock(r)
		case UpdateCreate, UpdateCreate2:
			b.GUID = r.PackedGUID()
			b.TypeID = r.U8()
			b.Movement = readMovementBlock(r)
			b.Values = readValues(r)
		case UpdateOutOfRange, UpdateNear:
			n := r.U32()
			if int64(n) > int64(r.Len()) {
				return blocks, fmt.Errorf("wow: %d GUIDs exceed packet size", n)
			}
			for j := uint32(0); j < n; j++ {
				b.GUIDs = append(b.GUIDs, r.PackedGUID())
			}
		default:
			if r.Err() == nil {
				return blocks, fmt.Errorf("wow: unknown update block type %d", b.Type)
			}
		}
		if err := r.Err(); err != nil {
			return blocks, err
		}
		blocks = append(blocks, b)
	}
	return blocks, nil
}

// Decompress turns an SMSG_COMPRESSED_UPDATE_OBJECT payload (u32 size + zlib)
// into the equivalent SMSG_UPDATE_OBJECT payload.
func Decompress(p []byte) ([]byte, error) {
	r := NewReader(p)
	size := r.U32()
	if err := r.Err(); err != nil {
		return nil, err
	}
	if size > maxUncompressed {
		return nil, fmt.Errorf("wow: compressed update of %d bytes exceeds limit", size)
	}
	zr, err := zlib.NewReader(bytes.NewReader(p[4:]))
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	out := make([]byte, size)
	if _, err := io.ReadFull(zr, out); err != nil {
		return nil, err
	}
	return out, nil
}

// Compress builds an SMSG_COMPRESSED_UPDATE_OBJECT payload.
func Compress(p []byte) []byte {
	w := NewWriter(len(p) + 16)
	w.U32(uint32(len(p)))
	buf := bytes.NewBuffer(w.Bytes())
	zw := zlib.NewWriter(buf)
	zw.Write(p)
	zw.Close()
	return buf.Bytes()
}

func readValues(r *Reader) []Field {
	masks := make([]uint32, r.U8())
	for i := range masks {
		masks[i] = r.U32()
	}
	var out []Field
	for i, m := range masks {
		for ; m != 0 && r.Err() == nil; m &= m - 1 {
			out = append(out, Field{Index: uint16(i*32 + bits.TrailingZeros32(m)), Value: r.U32()})
		}
	}
	return out
}

// readMovementBlock follows Object::BuildMovementUpdate.
func readMovementBlock(r *Reader) *MovementBlock {
	m := &MovementBlock{Flags: r.U16()}
	switch {
	case m.Flags&UpdateFlagLiving != 0:
		m.Info.Read(r)
		for i := range m.Speeds {
			m.Speeds[i] = r.F32()
		}
		if m.Info.Flags&MoveSplineEnabled != 0 {
			m.Spline = readSpline(r)
		}
		m.Pos, m.O = m.Info.Pos, m.Info.O
	case m.Flags&UpdateFlagPosition != 0:
		r.PackedGUID() // transport
		m.Pos = r.Vec3()
		r.Skip(12) // transport offset, or the position again
		m.O = r.F32()
		r.Skip(4) // corpse orientation
	case m.Flags&UpdateFlagStationaryPosition != 0:
		m.Pos, m.O = r.Vec3(), r.F32()
	}
	if m.Flags&UpdateFlagUnknown != 0 {
		r.Skip(4)
	}
	if m.Flags&UpdateFlagLowGUID != 0 {
		r.Skip(4)
	}
	if m.Flags&UpdateFlagHasTarget != 0 {
		m.Target = r.PackedGUID()
	}
	if m.Flags&UpdateFlagTransport != 0 {
		r.Skip(4)
	}
	if m.Flags&UpdateFlagVehicle != 0 {
		r.Skip(8)
	}
	if m.Flags&UpdateFlagRotation != 0 {
		r.Skip(8)
	}
	return m
}

// readSpline follows Movement::PacketBuilder::WriteCreate.
func readSpline(r *Reader) *SplineInfo {
	s := &SplineInfo{Flags: r.U32()}
	switch {
	case s.Flags&SplineFinalAngle != 0:
		r.Skip(4)
	case s.Flags&SplineFinalTarget != 0:
		r.Skip(8)
	case s.Flags&SplineFinalPoint != 0:
		r.Skip(12)
	}
	s.TimePassed, s.Duration = r.I32(), r.I32()
	r.Skip(4 + 16) // id, duration mods, vertical acceleration, effect start
	n := r.U32()
	if n > maxSplineNodes {
		r.fail(fmt.Errorf("wow: %d spline nodes exceeds limit", n))
		return s
	}
	for i := uint32(0); i < n && r.Err() == nil; i++ {
		s.Points = append(s.Points, r.Vec3())
	}
	r.Skip(1) // spline mode
	s.Final = r.Vec3()
	return s
}

// UpdateBuilder assembles SMSG_UPDATE_OBJECT payloads for tests and simulators.
type UpdateBuilder struct {
	w     *Writer
	count uint32
}

// NewUpdate returns an empty builder.
func NewUpdate() *UpdateBuilder { return &UpdateBuilder{w: NewWriter(256)} }

// Bytes returns the payload.
func (b *UpdateBuilder) Bytes() []byte {
	out := NewWriter(4 + len(b.w.b))
	out.U32(b.count)
	out.Raw(b.w.b)
	return out.Bytes()
}

func (b *UpdateBuilder) header(kind uint8, guid uint64) {
	b.count++
	b.w.U8(kind)
	b.w.PackedGUID(guid)
}

// CreateLiving adds a create block for a unit or player.
func (b *UpdateBuilder) CreateLiving(guid uint64, typeID uint8, self bool, info MovementInfo, speeds [9]float32, fields map[uint16]uint32) *UpdateBuilder {
	b.header(UpdateCreate, guid)
	b.w.U8(typeID)
	flags := UpdateFlagLiving | UpdateFlagStationaryPosition
	if self {
		flags |= UpdateFlagSelf
	}
	b.w.U16(flags)
	info.Write(b.w)
	for _, s := range speeds {
		b.w.F32(s)
	}
	writeValues(b.w, fields)
	return b
}

// CreateObject adds a create block for a stationary object (game object, corpse).
func (b *UpdateBuilder) CreateObject(guid uint64, typeID uint8, pos Vec3, o float32, fields map[uint16]uint32) *UpdateBuilder {
	b.header(UpdateCreate, guid)
	b.w.U8(typeID)
	b.w.U16(UpdateFlagStationaryPosition | UpdateFlagLowGUID)
	b.w.Vec3(pos)
	b.w.F32(o)
	b.w.U32(uint32(guid))
	writeValues(b.w, fields)
	return b
}

// CreateItem adds a create block for an item or container.
func (b *UpdateBuilder) CreateItem(guid uint64, typeID uint8, fields map[uint16]uint32) *UpdateBuilder {
	b.header(UpdateCreate, guid)
	b.w.U8(typeID)
	b.w.U16(UpdateFlagLowGUID)
	b.w.U32(uint32(guid))
	writeValues(b.w, fields)
	return b
}

// Values adds a values block.
func (b *UpdateBuilder) Values(guid uint64, fields map[uint16]uint32) *UpdateBuilder {
	b.header(UpdateValues, guid)
	writeValues(b.w, fields)
	return b
}

// OutOfRange adds an out-of-range block.
func (b *UpdateBuilder) OutOfRange(guids ...uint64) *UpdateBuilder {
	b.count++
	b.w.U8(UpdateOutOfRange)
	b.w.U32(uint32(len(guids)))
	for _, g := range guids {
		b.w.PackedGUID(g)
	}
	return b
}

func writeValues(w *Writer, fields map[uint16]uint32) {
	idx := make([]int, 0, len(fields))
	for i := range fields {
		idx = append(idx, int(i))
	}
	sort.Ints(idx)
	var masks []uint32
	if n := len(idx); n > 0 {
		masks = make([]uint32, idx[n-1]/32+1)
	}
	for _, i := range idx {
		masks[i/32] |= 1 << (i % 32)
	}
	w.U8(uint8(len(masks)))
	for _, m := range masks {
		w.U32(m)
	}
	for _, i := range idx {
		w.U32(fields[uint16(i)])
	}
}

// PutGUID stores a 64-bit value across two update fields.
func PutGUID(fields map[uint16]uint32, index uint16, v uint64) {
	fields[index], fields[index+1] = uint32(v), uint32(v>>32)
}

// PutFloat stores a float update field.
func PutFloat(fields map[uint16]uint32, index uint16, v float32) {
	fields[index] = math.Float32bits(v)
}
