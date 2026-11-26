// Code synced from shared/src/wow by scripts/sync.sh. DO NOT EDIT.

package wow

// High GUID values (AzerothCore ObjectGuid.h).
const (
	HighItem          = 0x4000
	HighPlayer        = 0x0000
	HighGameObject    = 0xF110
	HighTransport     = 0xF120
	HighUnit          = 0xF130
	HighPet           = 0xF140
	HighVehicle       = 0xF150
	HighDynamicObject = 0xF100
	HighCorpse        = 0xF101
	HighMOTransport   = 0x1FC0
)

// High returns the high part of a GUID.
func High(g uint64) uint16 { return uint16(g >> 48) }

// Entry returns the template entry encoded in creature and game object GUIDs.
func Entry(g uint64) uint32 {
	switch High(g) {
	case HighUnit, HighPet, HighVehicle, HighGameObject, HighTransport:
		return uint32(g>>24) & 0xFFFFFF
	}
	return 0
}

// Kind names the object family of a GUID.
func Kind(g uint64) string {
	switch High(g) {
	case HighPlayer:
		if g == 0 {
			return "none"
		}
		return "player"
	case HighUnit, HighVehicle:
		return "creature"
	case HighPet:
		return "pet"
	case HighGameObject, HighTransport, HighMOTransport:
		return "gameobject"
	case HighCorpse:
		return "corpse"
	case HighDynamicObject:
		return "dynamic"
	case HighItem:
		return "item"
	}
	return "unknown"
}
