// Code synced from shared/src/wow by scripts/sync.sh. DO NOT EDIT.

package wow

// Object type IDs.
const (
	TypeObject        uint8 = 0
	TypeItem          uint8 = 1
	TypeContainer     uint8 = 2
	TypeUnit          uint8 = 3
	TypePlayer        uint8 = 4
	TypeGameObject    uint8 = 5
	TypeDynamicObject uint8 = 6
	TypeCorpse        uint8 = 7
)

// Update field indices for build 12340, transcribed from AzerothCore UpdateFields.h.
const (
	ObjectFieldGUID  = 0x0000
	ObjectFieldEntry = 0x0003
	ObjectEnd        = 0x0006

	ItemFieldOwner         = ObjectEnd + 0x0000
	ItemFieldContained     = ObjectEnd + 0x0002
	ItemFieldStackCount    = ObjectEnd + 0x0008
	ItemFieldDurability    = ObjectEnd + 0x0036
	ItemFieldMaxDurability = ObjectEnd + 0x0037
	ItemEnd                = ObjectEnd + 0x003A

	ContainerFieldNumSlots = ItemEnd + 0x0000
	ContainerFieldSlot1    = ItemEnd + 0x0002
	ContainerEnd           = ItemEnd + 0x004A

	UnitFieldSummonedBy      = ObjectEnd + 0x0008
	UnitFieldCreatedBy       = ObjectEnd + 0x000A
	UnitFieldTarget          = ObjectEnd + 0x000C
	UnitFieldBytes0          = ObjectEnd + 0x0011 // race, class, gender, power type
	UnitFieldHealth          = ObjectEnd + 0x0012
	UnitFieldPower1          = ObjectEnd + 0x0013
	UnitFieldMaxHealth       = ObjectEnd + 0x001A
	UnitFieldMaxPower1       = ObjectEnd + 0x001B
	UnitFieldLevel           = ObjectEnd + 0x0030
	UnitFieldFactionTemplate = ObjectEnd + 0x0031
	UnitFieldFlags           = ObjectEnd + 0x0035
	UnitFieldCombatReach     = ObjectEnd + 0x003C
	UnitFieldBytes1          = ObjectEnd + 0x0044 // stand state, ...
	UnitDynamicFlags         = ObjectEnd + 0x0049
	UnitNPCFlags             = ObjectEnd + 0x004C
	UnitEnd                  = ObjectEnd + 0x008E

	PlayerFlags            = UnitEnd + 0x0002
	PlayerQuestLog1_1      = UnitEnd + 0x000A // 25 entries of 5 fields: id, state, counts (2), time
	PlayerQuestLogSize     = 5
	PlayerQuestLogCount    = 25
	PlayerFieldInvSlotHead = UnitEnd + 0x00B0 // 2 fields per slot; slots 0-18 equipped, 19-22 bags, 23-38 backpack
	PlayerXP               = UnitEnd + 0x01E6
	PlayerNextLevelXP      = UnitEnd + 0x01E7
	PlayerCharacterPoints1 = UnitEnd + 0x0368 // unspent talent points
	PlayerFieldCoinage     = UnitEnd + 0x03FE
	PlayerEnd              = UnitEnd + 0x049A

	GameObjectBytes1 = ObjectEnd + 0x000B // state, type, art kit, anim progress
	GameObjectEnd    = ObjectEnd + 0x000C

	DynamicObjectEnd = ObjectEnd + 0x0006

	CorpseFieldOwner = ObjectEnd + 0x0000
	CorpseEnd        = ObjectEnd + 0x001E
)

// FieldCount returns the number of update fields for an object type.
func FieldCount(typeID uint8) int {
	switch typeID {
	case TypeItem:
		return ItemEnd
	case TypeContainer:
		return ContainerEnd
	case TypeUnit:
		return UnitEnd
	case TypePlayer:
		return PlayerEnd
	case TypeGameObject:
		return GameObjectEnd
	case TypeDynamicObject:
		return DynamicObjectEnd
	case TypeCorpse:
		return CorpseEnd
	}
	return ObjectEnd
}

// Unit flags (UNIT_FIELD_FLAGS).
const (
	UnitFlagNonAttackable = 0x00000002
	UnitFlagDisableMove   = 0x00000004
	UnitFlagImmuneToPC    = 0x00000100
	UnitFlagStunned       = 0x00040000
	UnitFlagInCombat      = 0x00080000
	UnitFlagTaxiFlight    = 0x00100000
	UnitFlagConfused      = 0x00400000
	UnitFlagFleeing       = 0x00800000
	UnitFlagNotSelectable = 0x02000000
)

// Dynamic flags (UNIT_DYNAMIC_FLAGS).
const (
	DynLootable       = 0x01
	DynTapped         = 0x04
	DynTappedByPlayer = 0x08
	DynDead           = 0x20
)

// PlayerFlagGhost is set after the spirit is released.
const PlayerFlagGhost = 0x10

// NPC flags used for interaction decisions.
const (
	NPCGossip     = 0x00000001
	NPCQuestGiver = 0x00000002
	NPCVendor     = 0x00000080
	NPCRepair     = 0x00001000
)

// Inventory layout.
const (
	SlotBagStart      = 19
	SlotBackpackStart = 23
	SlotBackpackEnd   = 39
	BagMain           = 255 // INVENTORY_SLOT_BAG_0
)
