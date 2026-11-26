// Code synced from shared/src/wow by scripts/sync.sh. DO NOT EDIT.

package wow

// Movement flags (AzerothCore MovementFlags).
const (
	MoveForward         uint32 = 0x00000001
	MoveBackward        uint32 = 0x00000002
	MoveStrafeLeft      uint32 = 0x00000004
	MoveStrafeRight     uint32 = 0x00000008
	MoveLeft            uint32 = 0x00000010
	MoveRight           uint32 = 0x00000020
	MoveWalking         uint32 = 0x00000100
	MoveOnTransport     uint32 = 0x00000200
	MoveDisableGravity  uint32 = 0x00000400
	MoveRoot            uint32 = 0x00000800
	MoveFalling         uint32 = 0x00001000
	MoveFallingFar      uint32 = 0x00002000
	MoveSwimming        uint32 = 0x00200000
	MoveAscending       uint32 = 0x00400000
	MoveDescending      uint32 = 0x00800000
	MoveCanFly          uint32 = 0x01000000
	MoveFlying          uint32 = 0x02000000
	MoveSplineElevation uint32 = 0x04000000
	MoveSplineEnabled   uint32 = 0x08000000
	MoveWaterWalking    uint32 = 0x10000000
	MoveFallingSlow     uint32 = 0x20000000
	MoveHover           uint32 = 0x40000000

	// MoveMaskMoving covers flags that translate a unit.
	MoveMaskMoving = MoveForward | MoveBackward | MoveStrafeLeft | MoveStrafeRight |
		MoveFalling | MoveFallingFar | MoveAscending | MoveDescending
	// MoveMaskPersistent covers server-toggled states the client keeps reporting.
	MoveMaskPersistent = MoveDisableGravity | MoveCanFly | MoveWaterWalking | MoveFallingSlow | MoveHover
)

// Extra movement flags (flags2).
const (
	Move2AlwaysAllowPitching  uint16 = 0x0020
	Move2InterpolatedMovement uint16 = 0x0400
)

// Speed indices, in create-block order.
const (
	SpeedWalk = iota
	SpeedRun
	SpeedRunBack
	SpeedSwim
	SpeedSwimBack
	SpeedFlight
	SpeedFlightBack
	SpeedTurn
	SpeedPitch
)

// DefaultSpeeds are base player speeds (yards or radians per second).
var DefaultSpeeds = [9]float32{2.5, 7.0, 4.5, 4.722222, 2.5, 7.0, 4.5, 3.141594, 3.141594}

// MovementInfo is the movement block of MSG_MOVE_* packets, movement acks, and
// living create blocks (WorldSession::ReadMovementInfo / WriteMovementInfo).
type MovementInfo struct {
	Flags           uint32
	Flags2          uint16
	Time            uint32
	Pos             Vec3
	O               float32
	TransportGUID   uint64
	TransportPos    Vec3
	TransportO      float32
	TransportTime   uint32
	TransportSeat   uint8
	TransportTime2  uint32
	Pitch           float32
	FallTime        uint32
	Jump            [4]float32 // z speed, sin, cos, xy speed
	SplineElevation float32
}

func (m *MovementInfo) hasPitch() bool {
	return m.Flags&(MoveSwimming|MoveFlying) != 0 || m.Flags2&Move2AlwaysAllowPitching != 0
}

// Read decodes the block that follows a mover GUID.
func (m *MovementInfo) Read(r *Reader) {
	m.Flags, m.Flags2, m.Time = r.U32(), r.U16(), r.U32()
	m.Pos, m.O = r.Vec3(), r.F32()
	if m.Flags&MoveOnTransport != 0 {
		m.TransportGUID = r.PackedGUID()
		m.TransportPos, m.TransportO = r.Vec3(), r.F32()
		m.TransportTime, m.TransportSeat = r.U32(), r.U8()
		if m.Flags2&Move2InterpolatedMovement != 0 {
			m.TransportTime2 = r.U32()
		}
	}
	if m.hasPitch() {
		m.Pitch = r.F32()
	}
	m.FallTime = r.U32()
	if m.Flags&MoveFalling != 0 {
		for i := range m.Jump {
			m.Jump[i] = r.F32()
		}
	}
	if m.Flags&MoveSplineElevation != 0 {
		m.SplineElevation = r.F32()
	}
}

// Write encodes the block without the mover GUID.
func (m *MovementInfo) Write(w *Writer) {
	w.U32(m.Flags)
	w.U16(m.Flags2)
	w.U32(m.Time)
	w.Vec3(m.Pos)
	w.F32(m.O)
	if m.Flags&MoveOnTransport != 0 {
		w.PackedGUID(m.TransportGUID)
		w.Vec3(m.TransportPos)
		w.F32(m.TransportO)
		w.U32(m.TransportTime)
		w.U8(m.TransportSeat)
		if m.Flags2&Move2InterpolatedMovement != 0 {
			w.U32(m.TransportTime2)
		}
	}
	if m.hasPitch() {
		w.F32(m.Pitch)
	}
	w.U32(m.FallTime)
	if m.Flags&MoveFalling != 0 {
		for _, v := range m.Jump {
			w.F32(v)
		}
	}
	if m.Flags&MoveSplineElevation != 0 {
		w.F32(m.SplineElevation)
	}
}
