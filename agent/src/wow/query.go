// Code synced from shared/src/wow by scripts/sync.sh. DO NOT EDIT.

package wow

const notFound = 0x80000000

// NameInfo is an SMSG_NAME_QUERY_RESPONSE (NameQueryResponse::Write).
type NameInfo struct {
	GUID                uint64
	Unknown             bool
	Name, Realm         string
	Race, Gender, Class uint8
}

func ParseNameResponse(p []byte) (NameInfo, error) {
	r := NewReader(p)
	n := NameInfo{GUID: r.PackedGUID(), Unknown: r.U8() != 0}
	if !n.Unknown {
		n.Name, n.Realm = r.CString(), r.CString()
		n.Race, n.Gender, n.Class = r.U8(), r.U8(), r.U8()
	}
	return n, r.Err()
}

func BuildNameResponse(n NameInfo) []byte {
	w := NewWriter(32)
	w.PackedGUID(n.GUID)
	if n.Unknown {
		w.U8(1)
		return w.Bytes()
	}
	w.U8(0)
	w.CString(n.Name)
	w.CString(n.Realm)
	w.Raw([]byte{n.Race, n.Gender, n.Class, 0})
	return w.Bytes()
}

// CreatureInfo is an SMSG_CREATURE_QUERY_RESPONSE prefix.
type CreatureInfo struct {
	Entry              uint32
	Unknown            bool
	Name, Title        string
	Type, Family, Rank uint32
}

func ParseCreatureResponse(p []byte) (CreatureInfo, error) {
	r := NewReader(p)
	c := CreatureInfo{Entry: r.U32()}
	if c.Entry&notFound != 0 {
		c.Entry, c.Unknown = c.Entry&^notFound, true
		return c, r.Err()
	}
	c.Name = r.CString()
	r.CString()
	r.CString()
	r.CString()
	c.Title = r.CString()
	r.CString() // cursor icon
	r.Skip(4)   // type flags
	c.Type, c.Family, c.Rank = r.U32(), r.U32(), r.U32()
	return c, r.Err()
}

func BuildCreatureResponse(c CreatureInfo) []byte {
	w := NewWriter(64)
	w.U32(c.Entry)
	for _, s := range []string{c.Name, "", "", "", c.Title, ""} {
		w.CString(s)
	}
	for _, v := range []uint32{0, c.Type, c.Family, c.Rank, 0, 0, 0, 0, 0, 0} {
		w.U32(v)
	}
	return w.Bytes()
}

// GameObjectInfo is an SMSG_GAMEOBJECT_QUERY_RESPONSE prefix.
type GameObjectInfo struct {
	Entry           uint32
	Unknown         bool
	Type, DisplayID uint32
	Name            string
}

func ParseGameObjectResponse(p []byte) (GameObjectInfo, error) {
	r := NewReader(p)
	g := GameObjectInfo{Entry: r.U32()}
	if g.Entry&notFound != 0 {
		g.Entry, g.Unknown = g.Entry&^notFound, true
		return g, r.Err()
	}
	g.Type, g.DisplayID, g.Name = r.U32(), r.U32(), r.CString()
	return g, r.Err()
}

func BuildGameObjectResponse(g GameObjectInfo) []byte {
	w := NewWriter(64)
	w.U32(g.Entry)
	w.U32(g.Type)
	w.U32(g.DisplayID)
	for _, s := range []string{g.Name, "", "", "", "", "", ""} {
		w.CString(s)
	}
	w.Raw(make([]byte, 24*4+4+6*4))
	return w.Bytes()
}

// ItemInfo is an SMSG_ITEM_QUERY_SINGLE_RESPONSE prefix.
type ItemInfo struct {
	Entry               uint32
	Unknown             bool
	Class, Subclass     uint32
	Name                string
	Quality, Flags      uint32
	BuyPrice, SellPrice uint32
	InventoryType       uint32
}

func ParseItemResponse(p []byte) (ItemInfo, error) {
	r := NewReader(p)
	it := ItemInfo{Entry: r.U32()}
	if it.Entry&notFound != 0 {
		it.Entry, it.Unknown = it.Entry&^notFound, true
		return it, r.Err()
	}
	it.Class, it.Subclass = r.U32(), r.U32()
	r.Skip(4) // sound override subclass
	it.Name = r.CString()
	r.CString()
	r.CString()
	r.CString()
	r.Skip(4) // display id
	it.Quality, it.Flags = r.U32(), r.U32()
	r.Skip(4) // flags2
	it.BuyPrice, it.SellPrice, it.InventoryType = r.U32(), r.U32(), r.U32()
	return it, r.Err()
}

func BuildItemResponse(it ItemInfo) []byte {
	w := NewWriter(64)
	w.U32(it.Entry)
	w.U32(it.Class)
	w.U32(it.Subclass)
	w.U32(0)
	for _, s := range []string{it.Name, "", "", ""} {
		w.CString(s)
	}
	for _, v := range []uint32{0, it.Quality, it.Flags, 0, it.BuyPrice, it.SellPrice, it.InventoryType} {
		w.U32(v)
	}
	return w.Bytes()
}
