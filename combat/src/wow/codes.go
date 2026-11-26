// Code synced from shared/src/wow by scripts/sync.sh. DO NOT EDIT.

package wow

import "strconv"

func codeName(m map[uint8]string, v uint32) string {
	if v <= 0xFF {
		if n, ok := m[uint8(v)]; ok {
			return n
		}
	}
	return "unknown_" + strconv.FormatUint(uint64(v), 10)
}

// Names for server result codes, generated from AzerothCore headers.
func InventoryResultName(v uint8) string  { return codeName(inventoryResults, uint32(v)) }
func LootErrorName(v uint8) string        { return codeName(lootErrors, uint32(v)) }
func SellResultName(v uint8) string       { return codeName(sellResults, uint32(v)) }
func BuyResultName(v uint8) string        { return codeName(buyResults, uint32(v)) }
func QuestFailedName(v uint32) string     { return codeName(questFailedReasons, v) }
func QuestGiverStatusName(v uint8) string { return codeName(questGiverStatuses, uint32(v)) }
