// Code synced from shared/src/wow by scripts/sync.sh. DO NOT EDIT.

package wow

import "fmt"

// Monster move types (MonsterMoveType).
const (
	MonsterMoveNormal       = 0
	MonsterMoveStop         = 1
	MonsterMoveFacingSpot   = 2
	MonsterMoveFacingTarget = 3
	MonsterMoveFacingAngle  = 4
)

// MonsterMove is a server-driven path from SMSG_MONSTER_MOVE.
type MonsterMove struct {
	GUID     uint64
	Start    Vec3
	Type     uint8
	Flags    uint32
	Duration uint32 // milliseconds
	Dest     Vec3
}

// Stopped reports whether the unit stopped at Start.
func (m MonsterMove) Stopped() bool { return m.Type == MonsterMoveStop }

// ParseMonsterMove follows Movement::PacketBuilder::WriteMonsterMove. Cyclic
// paths report Dest = Start because their final vertex can be a placeholder.
func ParseMonsterMove(p []byte) (MonsterMove, error) {
	r := NewReader(p)
	m := MonsterMove{GUID: r.PackedGUID()}
	r.Skip(1) // MOVEMENTFLAG2_UNK7 toggle
	m.Start = r.Vec3()
	r.Skip(4) // spline id
	m.Type = r.U8()
	m.Dest = m.Start
	switch m.Type {
	case MonsterMoveStop:
		return m, r.Err()
	case MonsterMoveFacingSpot:
		r.Skip(12)
	case MonsterMoveFacingTarget:
		r.Skip(8)
	case MonsterMoveFacingAngle:
		r.Skip(4)
	}
	m.Flags = r.U32()
	if m.Flags&SplineAnimation != 0 {
		r.Skip(5)
	}
	m.Duration = r.U32()
	if m.Flags&SplineParabolic != 0 {
		r.Skip(8)
	}
	n := r.U32()
	if n > maxSplineNodes {
		return m, fmt.Errorf("wow: %d monster move nodes exceeds limit", n)
	}
	if m.Flags&(SplineFlying|SplineCatmullrom) != 0 {
		for i := uint32(0); i < n && r.Err() == nil; i++ {
			m.Dest = r.Vec3()
		}
	} else {
		m.Dest = r.Vec3()
		if n > 1 {
			r.Skip(int(n-1) * 4) // packed offsets of intermediate points
		}
	}
	if m.Flags&SplineCyclic != 0 {
		m.Dest = m.Start
	}
	return m, r.Err()
}

// BuildMonsterMove encodes a one-segment linear SMSG_MONSTER_MOVE for tests.
func BuildMonsterMove(guid uint64, start, dest Vec3, durationMs uint32) []byte {
	w := NewWriter(48)
	w.PackedGUID(guid)
	w.U8(0)
	w.Vec3(start)
	w.U32(1)
	w.U8(MonsterMoveNormal)
	w.U32(0)
	w.U32(durationMs)
	w.U32(1)
	w.Vec3(dest)
	return w.Bytes()
}
