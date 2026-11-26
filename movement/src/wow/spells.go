// Code synced from shared/src/wow by scripts/sync.sh. DO NOT EDIT.

package wow

import "strconv"

// SpellResultName names a SpellCastResult code, such as "out_of_range".
func SpellResultName(v uint8) string {
	if n, ok := spellCastResults[v]; ok {
		return n
	}
	return "unknown_" + strconv.FormatUint(uint64(v), 10)
}

// SpellRank returns the first-rank spell of id's rank chain and id's rank.
func SpellRank(id uint32) (first, rank uint32, ok bool) {
	r, ok := spellRanks[id]
	return r[0], r[1], ok
}
