// Code synced from shared/src/wow by scripts/sync.sh. DO NOT EDIT.

package wow

//go:generate python3 ../../../scripts/genfaction.py $AZEROTHCORE/data/sql/base/db_world/factiontemplate_dbc.sql faction_gen.go

type factionTemplate struct {
	faction, flags, our, friendly, hostile uint32
	enemies, friends                       [4]uint32
}

// FactionTemplateEntry::IsFriendlyTo.
func (a factionTemplate) friendlyTo(b factionTemplate) bool {
	if a.faction == b.faction {
		return true
	}
	if b.faction != 0 {
		for _, e := range a.enemies {
			if e == b.faction {
				return false
			}
		}
		for _, f := range a.friends {
			if f == b.faction {
				return true
			}
		}
	}
	return a.friendly&b.our != 0 || a.our&b.friendly != 0
}

// FactionTemplateEntry::IsHostileTo.
func (a factionTemplate) hostileTo(b factionTemplate) bool {
	if b.faction != 0 {
		for _, e := range a.enemies {
			if e == b.faction {
				return true
			}
		}
		for _, f := range a.friends {
			if f == b.faction {
				return false
			}
		}
	}
	return a.hostile&b.our != 0
}

// Reaction classifies two faction templates as "hostile", "friendly",
// "neutral", or "unknown". It uses FactionTemplate data in both directions and
// ignores reputation, which the server never sends per faction.
func Reaction(self, other uint32) string {
	a, ok1 := factionTemplates[self]
	b, ok2 := factionTemplates[other]
	switch {
	case !ok1 || !ok2:
		return "unknown"
	case a.hostileTo(b) || b.hostileTo(a):
		return "hostile"
	case a.friendlyTo(b) || b.friendlyTo(a):
		return "friendly"
	}
	return "neutral"
}
