package service

import (
	"fmt"
	"maps"

	interactv1 "agentwow-core/interact/src/api/interactv1"
	"agentwow-core/interact/src/wow"
	"google.golang.org/protobuf/proto"
)

func (s *Service) handle(op uint32, b []byte) error {
	r := wow.NewReader(b)
	switch op {
	case wow.SMSG_GOSSIP_MESSAGE:
		d := &interactv1.Dialog{Kind: "gossip", Npc: r.U64(), MenuId: r.U32()}
		r.U32() // NPC text id
		for n := min(r.U32(), 64); n > 0 && r.Err() == nil; n-- {
			o := &interactv1.GossipOption{Index: r.U32(), Icon: uint32(r.U8()), Coded: r.U8() != 0, BoxMoney: r.U32()}
			o.Text, o.BoxText = r.CString(), r.CString()
			d.Options = append(d.Options, o)
		}
		d.Quests = readOffers(r, r.U32())
		if err := r.Err(); err != nil {
			return err
		}
		s.setDialog(d)
	case wow.SMSG_QUESTGIVER_QUEST_LIST:
		d := &interactv1.Dialog{Kind: "quest_list", Npc: r.U64(), Greeting: r.CString()}
		r.Skip(8) // emote delay and emote
		d.Quests = readOffers(r, uint32(r.U8()))
		if err := r.Err(); err != nil {
			return err
		}
		s.setDialog(d)
	case wow.SMSG_QUESTGIVER_QUEST_DETAILS:
		npc := r.U64()
		r.U64() // player sharing the quest
		q := &interactv1.QuestDetails{QuestId: r.U32(), Title: r.CString(), Details: r.CString(), Objectives: r.CString(), AutoAccept: r.U8() != 0}
		if err := r.Err(); err != nil {
			return err
		}
		s.mu.Lock()
		s.quests[q.QuestId] = proto.Clone(q).(*interactv1.QuestDetails)
		s.mu.Unlock()
		s.setDialog(&interactv1.Dialog{Kind: "quest_details", Npc: npc, Details: q})
	case wow.SMSG_QUESTGIVER_REQUEST_ITEMS:
		npc := r.U64()
		p := &interactv1.QuestProgress{QuestId: r.U32(), Title: r.CString(), Text: r.CString()}
		r.Skip(20) // emote delay, emote, close on cancel, flags, suggested players
		p.RequiredMoney = r.U32()
		p.Required = readItems(r, 6)
		p.Completable = r.U32() != 0
		if err := r.Err(); err != nil {
			return err
		}
		s.setDialog(&interactv1.Dialog{Kind: "quest_progress", Npc: npc, Progress: p})
	case wow.SMSG_QUESTGIVER_OFFER_REWARD:
		npc := r.U64()
		q := &interactv1.QuestReward{QuestId: r.U32(), Title: r.CString(), Text: r.CString()}
		r.Skip(9) // enable next, flags, suggested players
		r.Skip(int(min(r.U32(), 4)) * 8)
		q.Choices, q.Rewards = readItems(r, 6), readItems(r, 4)
		if err := r.Err(); err != nil {
			return err
		}
		q.Money, q.Xp = r.U32(), r.U32() // informational; tolerate short packets
		s.setDialog(&interactv1.Dialog{Kind: "quest_reward", Npc: npc, Reward: q})
		return nil
	case wow.SMSG_GOSSIP_COMPLETE:
		s.setDialog(&interactv1.Dialog{Kind: "none"})
	case wow.SMSG_LIST_INVENTORY:
		d := &interactv1.Dialog{Kind: "vendor", Npc: r.U64()}
		for n := r.U8(); n > 0 && r.Err() == nil; n-- {
			v := &interactv1.VendorItem{Slot: r.U32(), Entry: r.U32()}
			r.Skip(4) // display
			v.Stock, v.Price = r.I32(), r.U32()
			r.Skip(4) // max durability
			v.Stack, v.ExtendedCost = r.U32(), r.U32()
			d.Vendor = append(d.Vendor, v)
		}
		if err := r.Err(); err != nil {
			return err
		}
		s.setDialog(d)
		return nil // an empty list carries a trailing error byte
	case wow.SMSG_QUESTGIVER_QUEST_COMPLETE:
		id, xp, money := r.U32(), r.U32(), r.U32()
		if err := r.Err(); err != nil {
			return err
		}
		s.mu.Lock()
		s.completed[id] = done{seq: s.bumpLocked(), xp: xp, money: money}
		s.mu.Unlock()
		s.log.Add("quest_completed", fmt.Sprintf("completed quest %d (+%d xp, +%d copper)", id, xp, money), "quest", u32s(id), "xp", u32s(xp))
		return nil
	case wow.SMSG_QUESTGIVER_QUEST_INVALID:
		reason := wow.QuestFailedName(r.U32())
		if err := r.Err(); err != nil {
			return err
		}
		s.mu.Lock()
		s.invalid = note{s.bumpLocked(), reason}
		s.mu.Unlock()
		s.log.Add("quest_invalid", "quest giver refused: "+reason, "reason", reason)
	case wow.SMSG_QUESTGIVER_QUEST_FAILED, wow.SMSG_QUESTUPDATE_FAILED:
		id := r.U32()
		if err := r.Err(); err != nil {
			return err
		}
		s.log.Add("quest_failed", fmt.Sprintf("quest %d failed", id), "quest", u32s(id))
		return nil
	case wow.SMSG_QUESTUPDATE_ADD_KILL:
		id, entry, count, need := r.U32(), r.U32(), r.U32(), r.U32()
		if err := r.Err(); err != nil {
			return err
		}
		s.log.Add("quest_progress", fmt.Sprintf("quest %d: %d/%d (creature or object %d)", id, count, need, entry),
			"quest", u32s(id), "entry", u32s(entry), "count", u32s(count), "required", u32s(need))
		return nil
	case wow.SMSG_QUESTUPDATE_ADD_ITEM:
		s.log.Add("quest_progress", "quest item progress")
		return nil
	case wow.SMSG_QUESTUPDATE_COMPLETE:
		id := r.U32()
		if err := r.Err(); err != nil {
			return err
		}
		s.log.Add("quest_objectives_complete", fmt.Sprintf("quest %d objectives complete; turn it in", id), "quest", u32s(id))
	case wow.SMSG_QUESTGIVER_STATUS:
		g, st := r.U64(), r.U8()
		if err := r.Err(); err != nil {
			return err
		}
		s.mu.Lock()
		s.statuses[g] = st
		s.statusSeq = s.bumpLocked()
		s.mu.Unlock()
	case wow.SMSG_QUESTGIVER_STATUS_MULTIPLE:
		all := map[uint64]uint8{}
		for n := min(r.U32(), 1024); n > 0 && r.Err() == nil; n-- {
			g := r.U64()
			all[g] = r.U8()
		}
		if err := r.Err(); err != nil {
			return err
		}
		s.mu.Lock()
		s.statuses = all
		s.statusSeq = s.bumpLocked()
		s.mu.Unlock()
	case wow.SMSG_LOOT_RESPONSE:
		l := loot{guid: r.U64(), removed: map[uint8]bool{}}
		if kind := r.U8(); kind == 0 {
			l.err = wow.LootErrorName(r.U8())
		} else {
			l.money = r.U32()
			for n := r.U8(); n > 0 && r.Err() == nil; n-- {
				it := lootItem{slot: r.U8(), entry: r.U32(), count: r.U32()}
				r.Skip(12) // display, random suffix, random property
				it.slotType = r.U8()
				l.items = append(l.items, it)
			}
		}
		if err := r.Err(); err != nil {
			return err
		}
		s.mu.Lock()
		l.seq = s.bumpLocked()
		s.loot = l
		s.mu.Unlock()
	case wow.SMSG_LOOT_REMOVED:
		slot := r.U8()
		if err := r.Err(); err != nil {
			return err
		}
		s.mu.Lock()
		if s.loot.removed != nil {
			s.loot.removed[slot] = true
		}
		s.bumpLocked()
		s.mu.Unlock()
	case wow.SMSG_LOOT_MONEY_NOTIFY, wow.SMSG_LOOT_CLEAR_MONEY:
		s.mu.Lock()
		s.loot.moneyTaken = true
		s.bumpLocked()
		s.mu.Unlock()
		return nil
	case wow.SMSG_LOOT_RELEASE_RESPONSE:
		s.mu.Lock()
		s.loot.released = true
		s.bumpLocked()
		s.mu.Unlock()
		return nil
	case wow.SMSG_ITEM_PUSH_RESULT:
		player := r.U64()
		r.Skip(12) // received, created, chat
		r.Skip(5)  // bag, slot
		entry := r.U32()
		r.Skip(8) // suffix factor, random property
		count := r.U32()
		if err := r.Err(); err != nil || player != s.self {
			return err
		}
		s.log.Add("item_received", fmt.Sprintf("received %d of item %d", count, entry), "entry", u32s(entry), "count", u32s(count))
		return nil
	case wow.SMSG_INVENTORY_CHANGE_FAILURE:
		code := r.U8()
		if err := r.Err(); err != nil || code == 0 {
			return err
		}
		reason := wow.InventoryResultName(code)
		s.mu.Lock()
		s.invFail = note{s.bumpLocked(), reason}
		s.mu.Unlock()
		s.log.Add("inventory_error", reason, "reason", reason)
		return nil
	case wow.SMSG_SELL_ITEM, wow.SMSG_BUY_FAILED:
		// An optional u32 sits before the code, so the code is the last byte.
		if len(b) < 13 {
			return wow.ErrShort
		}
		sell := op == wow.SMSG_SELL_ITEM
		reason := wow.BuyResultName(b[len(b)-1])
		if sell {
			reason = wow.SellResultName(b[len(b)-1])
		}
		s.mu.Lock()
		if sell {
			s.sellFail = note{s.bumpLocked(), reason}
		} else {
			s.buyFail = note{s.bumpLocked(), reason}
		}
		s.mu.Unlock()
		s.log.Add(map[bool]string{true: "sell_failed", false: "buy_failed"}[sell], reason, "reason", reason)
		return nil
	case wow.SMSG_BUY_ITEM:
		s.mu.Lock()
		s.bought = s.bumpLocked()
		s.mu.Unlock()
		return nil
	}
	return r.Err()
}

func readOffers(r *wow.Reader, n uint32) []*interactv1.QuestOffer {
	var out []*interactv1.QuestOffer
	for n = min(n, 64); n > 0 && r.Err() == nil; n-- {
		q := &interactv1.QuestOffer{QuestId: r.U32(), Icon: r.U32(), Level: r.I32()}
		r.Skip(5) // flags, repeatable
		q.Title = r.CString()
		out = append(out, q)
	}
	return out
}

func readItems(r *wow.Reader, limit uint32) []*interactv1.ItemCount {
	var out []*interactv1.ItemCount
	for n := min(r.U32(), limit); n > 0 && r.Err() == nil; n-- {
		out = append(out, &interactv1.ItemCount{Entry: r.U32(), Count: r.U32()})
		r.Skip(4) // display
	}
	return out
}

func (s *Service) setDialog(d *interactv1.Dialog) {
	s.mu.Lock()
	s.dialog, s.dialogSeq = d, s.bumpLocked()
	s.mu.Unlock()
}

// bumpLocked records a state change and wakes waiters.
func (s *Service) bumpLocked() uint64 {
	s.seq++
	close(s.changed)
	s.changed = make(chan struct{})
	return s.seq
}

func (l loot) clone() loot {
	l.items = append([]lootItem(nil), l.items...)
	l.removed = maps.Clone(l.removed)
	return l
}
