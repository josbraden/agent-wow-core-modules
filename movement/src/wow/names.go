// Code synced from shared/src/wow by scripts/sync.sh. DO NOT EDIT.

package wow

import "strconv"

var (
	raceNames     = map[uint8]string{1: "human", 2: "orc", 3: "dwarf", 4: "night_elf", 5: "undead", 6: "tauren", 7: "gnome", 8: "troll", 10: "blood_elf", 11: "draenei"}
	classNames    = map[uint8]string{1: "warrior", 2: "paladin", 3: "hunter", 4: "rogue", 5: "priest", 6: "death_knight", 7: "shaman", 8: "mage", 9: "warlock", 11: "druid"}
	powerNames    = map[uint8]string{0: "mana", 1: "rage", 2: "focus", 3: "energy", 4: "happiness", 5: "runes", 6: "runic_power"}
	creatureTypes = map[uint32]string{1: "beast", 2: "dragonkin", 3: "demon", 4: "elemental", 5: "giant", 6: "undead", 7: "humanoid",
		8: "critter", 9: "mechanical", 10: "not_specified", 11: "totem", 12: "non_combat_pet", 13: "gas_cloud"}
	creatureRanks   = map[uint32]string{0: "normal", 1: "elite", 2: "rare_elite", 3: "boss", 4: "rare"}
	gameObjectTypes = []string{"door", "button", "quest_giver", "chest", "binder", "generic", "trap", "chair", "spell_focus", "text",
		"goober", "transport", "area_damage", "camera", "map_object", "mo_transport", "duel_arbiter", "fishing_node", "summoning_ritual",
		"mailbox", "do_not_use", "guard_post", "spell_caster", "meeting_stone", "flag_stand", "fishing_hole", "flag_drop", "mini_game",
		"lottery_kiosk", "capture_point", "aura_generator", "dungeon_difficulty", "barber_chair", "destructible_building", "guild_bank", "trapdoor"}
	qualityNames = []string{"poor", "common", "uncommon", "rare", "epic", "legendary", "artifact", "heirloom"}
	npcRoles     = []struct {
		flag uint32
		name string
	}{{0x1, "gossip"}, {0x2, "quest_giver"}, {0x10, "trainer"}, {0x80, "vendor"}, {0x1000, "repair"}, {0x2000, "flight_master"},
		{0x4000, "spirit_healer"}, {0x8000, "spirit_guide"}, {0x10000, "innkeeper"}, {0x20000, "banker"}, {0x200000, "auctioneer"}, {0x400000, "stable_master"}}
)

func named[K comparable](m map[K]string, k K, n uint64) string {
	if s, ok := m[k]; ok {
		return s
	}
	return "unknown_" + strconv.FormatUint(n, 10)
}

func RaceName(v uint8) string          { return named(raceNames, v, uint64(v)) }
func ClassName(v uint8) string         { return named(classNames, v, uint64(v)) }
func PowerName(v uint8) string         { return named(powerNames, v, uint64(v)) }
func CreatureTypeName(v uint32) string { return named(creatureTypes, v, uint64(v)) }
func RankName(v uint32) string         { return named(creatureRanks, v, uint64(v)) }

func GenderName(v uint8) string {
	switch v {
	case 0:
		return "male"
	case 1:
		return "female"
	}
	return "none"
}

func GameObjectTypeName(v uint32) string {
	if int(v) < len(gameObjectTypes) {
		return gameObjectTypes[v]
	}
	return "unknown_" + strconv.FormatUint(uint64(v), 10)
}

func QualityName(v uint32) string {
	if int(v) < len(qualityNames) {
		return qualityNames[v]
	}
	return "unknown"
}

// NPCRoles lists the interaction roles in an NPC flag mask.
func NPCRoles(flags uint32) []string {
	var out []string
	for _, r := range npcRoles {
		if flags&r.flag != 0 {
			out = append(out, r.name)
		}
	}
	return out
}

// Alliance reports whether a race belongs to the Alliance.
func Alliance(race uint8) bool {
	switch race {
	case 1, 3, 4, 7, 11:
		return true
	}
	return false
}
