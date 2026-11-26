package wow

import (
	"math"
	"testing"
)

func TestPackedGUIDAndShortReads(t *testing.T) {
	for _, g := range []uint64{0, 1, 0xF130000000123456, 0x0102030405060708, math.MaxUint64} {
		w := NewWriter(9)
		w.PackedGUID(g)
		r := NewReader(w.Bytes())
		if got := r.PackedGUID(); got != g || r.Len() != 0 || r.Err() != nil {
			t.Fatalf("packed %x -> %x (len %d, err %v)", g, got, r.Len(), r.Err())
		}
	}
	r := NewReader([]byte{1, 2, 3})
	if r.U32() != 0 || r.Err() == nil || r.U8() != 0 || r.CString() != "" {
		t.Fatal("short read must be sticky and return zero values")
	}
}

func TestMovementInfoRoundTrip(t *testing.T) {
	in := MovementInfo{
		Flags: MoveForward | MoveOnTransport | MoveFalling | MoveSwimming | MoveSplineElevation, Flags2: Move2InterpolatedMovement,
		Time: 1234, Pos: Vec3{1, 2, 3}, O: 1.5, TransportGUID: 0x1FC0000000000042, TransportPos: Vec3{4, 5, 6}, TransportO: 0.5,
		TransportTime: 99, TransportSeat: 2, TransportTime2: 77, Pitch: 0.25, FallTime: 500, Jump: [4]float32{-7, 0.5, 0.8, 3}, SplineElevation: 1.25,
	}
	w := NewWriter(64)
	in.Write(w)
	var out MovementInfo
	r := NewReader(w.Bytes())
	out.Read(r)
	if r.Err() != nil || r.Len() != 0 || out != in {
		t.Fatalf("round trip mismatch:\n%+v\n%+v", in, out)
	}
}

func TestUpdateRoundTripAndCompression(t *testing.T) {
	self, mob, chest := uint64(42), uint64(0xF130000AB0001234), uint64(0xF110000C80000055)
	pf := map[uint16]uint32{ObjectFieldEntry: 0, UnitFieldHealth: 100, UnitFieldLevel: 5, PlayerFieldCoinage: 777}
	PutGUID(pf, UnitFieldTarget, mob)
	info := MovementInfo{Pos: Vec3{-8949.95, -132.49, 83.53}, O: 0.6}
	payload := NewUpdate().
		CreateLiving(self, TypePlayer, true, info, DefaultSpeeds, pf).
		CreateObject(chest, TypeGameObject, Vec3{10, 20, 30}, 1, map[uint16]uint32{ObjectFieldEntry: 3300}).
		Values(self, map[uint16]uint32{UnitFieldHealth: 80}).
		OutOfRange(mob).Bytes()
	for name, p := range map[string][]byte{"plain": payload, "compressed": mustDecompress(t, Compress(payload))} {
		blocks, err := ParseUpdate(p)
		if err != nil || len(blocks) != 4 {
			t.Fatalf("%s: %d blocks, %v", name, len(blocks), err)
		}
		b := blocks[0]
		if b.GUID != self || b.TypeID != TypePlayer || !b.Movement.Living() || b.Movement.Pos != info.Pos || b.Movement.Speeds[SpeedRun] != 7 {
			t.Fatalf("%s: bad self block %+v", name, b.Movement)
		}
		got := map[uint16]uint32{}
		for _, f := range b.Values {
			got[f.Index] = f.Value
		}
		if got[PlayerFieldCoinage] != 777 || uint64(got[UnitFieldTarget])|uint64(got[UnitFieldTarget+1])<<32 != mob {
			t.Fatalf("%s: values %v", name, got)
		}
		if blocks[1].Movement.Pos != (Vec3{10, 20, 30}) || blocks[2].Values[0] != (Field{UnitFieldHealth, 80}) || blocks[3].GUIDs[0] != mob {
			t.Fatalf("%s: later blocks wrong", name)
		}
	}
	if _, err := ParseUpdate(payload[:len(payload)-3]); err == nil {
		t.Fatal("truncated update must fail")
	}
}

func mustDecompress(t *testing.T, p []byte) []byte {
	out, err := Decompress(p)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestSplineCreateBlock(t *testing.T) {
	w := NewWriter(128)
	w.U32(1)
	w.U8(UpdateCreate)
	w.PackedGUID(0xF130000001000001)
	w.U8(TypeUnit)
	w.U16(UpdateFlagLiving | UpdateFlagHasTarget)
	(&MovementInfo{Flags: MoveSplineEnabled | MoveForward, Pos: Vec3{1, 1, 1}}).Write(w)
	for range 9 {
		w.F32(7)
	}
	w.U32(SplineFinalPoint) // spline flags with a facing point
	w.Vec3(Vec3{9, 9, 9})
	w.I32(250)
	w.I32(1000)
	w.U32(7)
	w.Raw(make([]byte, 16))
	w.U32(2)
	w.Vec3(Vec3{1, 1, 1})
	w.Vec3(Vec3{5, 5, 1})
	w.U8(0)
	w.Vec3(Vec3{5, 5, 1})
	w.PackedGUID(42) // target
	w.U8(0)          // empty values block
	blocks, err := ParseUpdate(w.Bytes())
	if err != nil || blocks[0].Movement.Spline == nil || blocks[0].Movement.Spline.Final != (Vec3{5, 5, 1}) ||
		blocks[0].Movement.Spline.Duration != 1000 || blocks[0].Movement.Target != 42 {
		t.Fatalf("spline block: %+v %v", blocks, err)
	}
}

func TestMonsterMove(t *testing.T) {
	m, err := ParseMonsterMove(BuildMonsterMove(7, Vec3{1, 2, 3}, Vec3{4, 5, 6}, 1500))
	if err != nil || m.GUID != 7 || m.Start != (Vec3{1, 2, 3}) || m.Dest != (Vec3{4, 5, 6}) || m.Duration != 1500 || m.Stopped() {
		t.Fatalf("%+v %v", m, err)
	}
	w := NewWriter(64) // catmull-rom path with a facing target and three nodes
	w.PackedGUID(7)
	w.U8(0)
	w.Vec3(Vec3{1, 2, 3})
	w.U32(9)
	w.U8(MonsterMoveFacingTarget)
	w.U64(42)
	w.U32(SplineFlying)
	w.U32(900)
	w.U32(3)
	for _, p := range []Vec3{{2, 2, 3}, {3, 3, 3}, {8, 8, 8}} {
		w.Vec3(p)
	}
	if m, err = ParseMonsterMove(w.Bytes()); err != nil || m.Dest != (Vec3{8, 8, 8}) || m.Duration != 900 {
		t.Fatalf("catmull-rom: %+v %v", m, err)
	}
}

func TestOpcodesMatchProtocol(t *testing.T) {
	for label, want := range map[string]uint32{"SMSG_UPDATE_OBJECT": 0x0A9, "MSG_MOVE_HEARTBEAT": 0x0EE, "SMSG_LOGIN_VERIFY_WORLD": 0x236,
		"SMSG_COMPRESSED_UPDATE_OBJECT": 0x1F6, "CMSG_CAST_SPELL": 0x12E, "SMSG_MESSAGECHAT": 0x096} {
		if got := Op(label); got != want {
			t.Errorf("%s = 0x%x, want 0x%x", label, got, want)
		}
	}
}

func TestReaction(t *testing.T) {
	for _, c := range []struct {
		self, other uint32
		want        string
	}{{1, 14, "hostile"}, {1, 7, "neutral"}, {1, 11, "friendly"}, {1, 2, "hostile"}, {1, 1, "friendly"}, {1610, 1, "hostile"}, {1, 35, "friendly"}, {1, 999999, "unknown"}} {
		if got := Reaction(c.self, c.other); got != c.want {
			t.Errorf("Reaction(%d, %d) = %s, want %s", c.self, c.other, got, c.want)
		}
	}
}

func TestQueryParsers(t *testing.T) {
	n, err := ParseNameResponse(BuildNameResponse(NameInfo{GUID: 9, Name: "Arlen", Race: 1, Class: 1}))
	if err != nil || n.Name != "Arlen" || n.Race != 1 || n.Unknown {
		t.Fatalf("name %+v %v", n, err)
	}
	if n, _ = ParseNameResponse(BuildNameResponse(NameInfo{GUID: 9, Unknown: true})); !n.Unknown {
		t.Fatal("unknown name")
	}
	c, err := ParseCreatureResponse(BuildCreatureResponse(CreatureInfo{Entry: 6, Name: "Kobold Vermin", Type: 7, Rank: 1}))
	if err != nil || c.Name != "Kobold Vermin" || c.Type != 7 || c.Rank != 1 {
		t.Fatalf("creature %+v %v", c, err)
	}
	g, err := ParseGameObjectResponse(BuildGameObjectResponse(GameObjectInfo{Entry: 3300, Type: 3, Name: "Chest"}))
	if err != nil || g.Name != "Chest" || g.Type != 3 {
		t.Fatalf("gameobject %+v %v", g, err)
	}
	it, err := ParseItemResponse(BuildItemResponse(ItemInfo{Entry: 117, Name: "Tough Jerky", Quality: 1, SellPrice: 1}))
	if err != nil || it.Name != "Tough Jerky" || it.SellPrice != 1 {
		t.Fatalf("item %+v %v", it, err)
	}
	w := NewWriter(4)
	w.U32(117 | 0x80000000)
	if it, _ = ParseItemResponse(w.Bytes()); !it.Unknown || it.Entry != 117 {
		t.Fatal("not-found item")
	}
}

func TestGeometry(t *testing.T) {
	a, b := Vec3{0, 0, 0}, Vec3{3, 4, 10}
	if a.Dist2D(b) != 5 || a.Toward(b, 2.5) != (Vec3{1.5, 2, 5}) || a.Toward(b, 9) != b {
		t.Fatal("distance or toward")
	}
	if o := a.Angle(Vec3{0, -1, 0}); math.Abs(float64(o)-3*math.Pi/2) > 1e-5 {
		t.Fatalf("angle %v", o)
	}
	if Entry(0xF130000AB0001234) != 0xAB0 || Kind(0xF130000AB0001234) != "creature" || Kind(42) != "player" {
		t.Fatal("guid helpers")
	}
}

func TestSpellTables(t *testing.T) {
	if SpellResultName(97) != "out_of_range" || SpellResultName(85) != "no_power" || SpellResultName(254) != "unknown_254" {
		t.Fatal("spell cast result names")
	}
	if f, r, ok := SpellRank(284); !ok || f != 78 || r != 2 {
		t.Fatalf("Heroic Strike rank 2: %d %d %v", f, r, ok)
	}
	if _, _, ok := SpellRank(6673 + 1000000); ok {
		t.Fatal("unranked spell")
	}
}

func TestResultCodeNames(t *testing.T) {
	if InventoryResultName(4) != "bag_full" || LootErrorName(4) != "too_far" || QuestGiverStatusName(8) != "available" ||
		QuestGiverStatusName(10) != "reward" || QuestFailedName(7) != "quest_already_done" || QuestFailedName(9999) != "unknown_9999" {
		t.Fatal("result code names")
	}
}
