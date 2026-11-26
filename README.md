# agent-wow core modules

Gameplay modules for [agent-wow](https://github.com/agent-wow/agent-wow), built
on the structure of
[go-module-template](https://github.com/agent-wow/go-module-template), for AI
agents playing WoW 3.3.5a on AzerothCore.

| Module | Requires | Status |
| --- | --- | --- |
| `movement` | — | Ready: position authority, locomotion, and every server-forced movement ack |
| `world` | movement | Ready: objects, names, nearby search, hostility, inventory, quest log, events |
| `combat` | world, movement | Ready: spells and ranks, casting with server verdicts, auto-attack, fight and revive jobs |
| `interact` | world, movement | Ready: looting, NPC dialogs, quest accept and turn-in, vendors, game objects |
| `chat` | — | Next: messages, whispers, group invites |
| `agent` | movement, world, combat, interact | Ready: one `observe` call that briefs an LLM, and a merged event feed |

## Install

Each module directory is a complete agent-wow module package. Copy the ones you
want into your module directory (`./modules` in
[agent-wow-workspace](https://github.com/agent-wow/agent-wow-workspace), or
`~/.config/agent-wow/modules`), keeping the directory name, which becomes the
RPC prefix:

```sh
cp -r movement world combat interact agent ~/.config/agent-wow/modules/
agent-wow module list
agent-wow char play <character>
```

agent-wow builds each container from its own Dockerfile; no local Go or protoc
is needed. Install a module's `requires` alongside it.

## Using movement

`scripts/rpc.sh` wraps the JSON-RPC endpoint (`AGENT_WOW_WORLDRPC_PORT`, default 8086).

```sh
scripts/rpc.sh movement.state
scripts/rpc.sh movement.move_to '{"x":-8913.2,"y":-136.7,"z":81.9}'
scripts/rpc.sh movement.wait '{"id":"move-1","timeout_ms":20000}'
scripts/rpc.sh movement.move_to '{"path":[{"x":-8920,"y":-140,"z":82},{"x":-8935,"y":-150,"z":83}],"within":2}'
scripts/rpc.sh movement.face '{"point":{"x":-8940,"y":-150}}'
scripts/rpc.sh movement.stop
scripts/rpc.sh movement.events '{"since":0}'
```

| Method | Params | Result |
| --- | --- | --- |
| `state` | — | Map, position, orientation, `phase` (`idle`, `moving`, `unknown`, `loading`, `dead`, `no_control`, `rooted`, `stunned`, `flight`), speeds, `epoch`, current job |
| `move_to` | `x`,`y`,`z` or `path`; `within`, `walk`, `timeout_ms` | Job. A new order redirects a moving character without stopping it |
| `face` | `point` or `orientation` (radians) | State; stops any movement |
| `stop` | — | State |
| `job`, `wait`, `cancel` | `id` (empty: current or latest); `timeout_ms` for wait (≤ 25000) | Job |
| `events` | `since`, `limit` | Events and `next` cursor |

Coordinates are server coordinates (+X north). Movement is straight-line
between waypoints with height interpolated linearly, because the client has no
terrain or navmesh data; give waypoints around obstacles. `epoch` increments
whenever the server relocates the character, so agents can detect teleports.

### What the module handles for you

The WoW client is authoritative for its own position, so movement is the
single writer of movement packets. It sends `MSG_MOVE_START_FORWARD`, facing
changes at waypoints, heartbeats every 500 ms, and `MSG_MOVE_STOP`, timestamped
with agent-wow's session clock. It also acknowledges everything the server
forces on the character, which agent-wow's core does not:

- Near teleports (`MSG_MOVE_TELEPORT_ACK`) and far teleports (`SMSG_NEW_WORLD`
  → `MSG_MOVE_WORLDPORT_ACK`). Without these acks a character stays in limbo
  after hearthstones, portals, graveyard releases, or dungeon deaths.
- Speed changes, echoing the exact value (AzerothCore kicks clients that report
  a faster speed than it set), roots, water walk, hover, feather fall, flight,
  gravity, collision height, knockbacks, loss of control, and bundled
  `SMSG_MULTIPLE_MOVES` packets.

## Using world

```sh
scripts/rpc.sh world.self
scripts/rpc.sh world.nearby '{"attackable":true,"radius":40}'
scripts/rpc.sh world.nearby '{"role":"vendor"}'
scripts/rpc.sh world.nearby '{"kind":"gameobject","name":"chest"}'
scripts/rpc.sh world.object '{"guid":"17370798829413958923"}'
scripts/rpc.sh world.inventory
scripts/rpc.sh world.events '{"since":0}'
```

| Method | Params | Result |
| --- | --- | --- |
| `self` | — | Level, race, class, health, power (rage and runic power in display units), XP, money in copper, combat and death state, target, talent points, quest log with objective counters, and the live position from `movement` |
| `nearby` | `radius` (50), `kind` (`any`, `unit`, `player`, `creature`, `pet`, `gameobject`, `corpse`), `name`, `entry`, `alive`, `hostile`, `attackable`, `lootable`, `role`, `limit` (25) | Entities sorted by distance, plus `total` matches |
| `object` | `guid` | One entity, or `NOT_FOUND` once it leaves visibility |
| `inventory` | — | Equipped items, bags, and bag contents with names, quality, stack counts, durability, and sell prices; free and total slots |
| `item_info` | `entries` | Cached item templates; unknown ones come back in `pending` while they are looked up |
| `events` | `since`, `limit` | `targeted` (a unit targets you), `died`, `spirit_released`, `resurrected`, `level_up`, `combat_started`, `combat_ended`, `money_changed`, `xp_gained`, `map_changed` |

Entities carry name, level, health, position (creature paths are interpolated
between server updates), `reaction`, `attackable`, `lootable`,
`tapped_by_other`, `targeting_me`, NPC `roles` (vendor, quest_giver, trainer,
repair, flight_master, ...), creature type and rank, and game object type.

- **Hostility.** `reaction` applies AzerothCore's own FactionTemplate rules in
  both directions. The server never sends per-faction reputation, so standings
  that override templates (for example hated reputations) are not reflected.
  `attackable` is a heuristic: living, untapped, not friendly, and not flagged
  immune or unselectable.
- **Names.** The module looks up unknown names, creatures, objects, and items
  in the background, once per key every 10 s, with at most 8 awaiting replies:
  replies share the module's 64-packet queue, and agent-wow ends the session
  if any module's queue overflows. Fields are empty until the
  server answers, usually within one round trip; call again shortly.

## Using combat

```sh
scripts/rpc.sh world.nearby '{"attackable":true,"limit":5}'
scripts/rpc.sh combat.engage '{"guid":"17370798829413958923","rotation":[78]}'
scripts/rpc.sh combat.wait '{"timeout_ms":25000}'
scripts/rpc.sh combat.cast '{"spell_id":6673}'
scripts/rpc.sh combat.spells
scripts/rpc.sh combat.revive
```

| Method | Params | Result |
| --- | --- | --- |
| `status` | — | Auto-attack state and target, current cast, global cooldown, attackers in the last 10 s, damage dealt and taken, kills, XP, current job |
| `spells` | — | Known spell IDs with rank chain (`firstRank`, `rank`) and remaining cooldown |
| `cast` | `spell_id` (any rank), `target` or `dest`, `wait_ms` (2000) | The server's verdict: `succeeded`, `casting`, `failed`, or `interrupted`, with a reason such as `out_of_range`, `no_power`, `not_ready`, `line_of_sight`, or `unit_not_infront` |
| `target`, `attack`, `stop_attack` | `guid` | Select a unit, start melee auto-attack, or stop it |
| `engage` | `guid`, `rotation`, `range` (0 = melee), `auto_attack`, `timeout_ms` (120000) | Job: approach, face, auto-attack, and cast the rotation until the target dies; the result carries `name` and `xp` |
| `revive` | — | Job: release the spirit, run the ghost back to the corpse, wait out the reclaim delay, and resurrect |
| `job`, `wait`, `cancel`, `events` | as in movement | Events: `attacked`, `kill`, `cast_failed`, `cast_interrupted`, `spell_learned`, `spells_loaded` |

A typical agent loop: `world.nearby` with `attackable`, `combat.engage` the
closest target and `combat.wait` on it, then check `world.self`; if `dead`,
run `combat.revive`.

- **Spells are IDs.** Spell names live in the client's DBC files, which the
  protocol never sends and AzerothCore does not ship. Rank chains do ship (in
  `spell_ranks`), so pass any rank, usually rank 1 (78 is Heroic Strike), and
  the module casts the highest rank the character knows.
- **Rotation.** Spells are tried in priority order, skipping ones on cooldown
  or during the global cooldown or a cast. After a failure the same spell
  waits 1 s for range, power, facing, or readiness problems and 5 s for
  anything else. The rotation does not track resources or buffs.
- **Engage ends** when the target dies (success) or turns out to be friendly,
  tapped by another player, unattackable for 5 s while in range (evading),
  out of sight, or still alive at the timeout, or when the character dies.
- **Revive** handles corpses on the current map. After a dungeon death it runs
  to the entrance and finishes with `at_entrance`; step through the portal to
  resurrect. Spirit healers are not supported yet.

## Using interact

```sh
scripts/rpc.sh world.nearby '{"lootable":true}'
scripts/rpc.sh interact.loot '{"guid":"17370798829413958923"}'
scripts/rpc.sh interact.quest_givers
scripts/rpc.sh interact.talk '{"guid":"17370798829413958924"}'
scripts/rpc.sh interact.dialog
scripts/rpc.sh interact.accept_quest '{"npc":"17370798829413958924","quest_id":33}'
scripts/rpc.sh interact.quest_log
scripts/rpc.sh interact.turn_in '{"npc":"17370798829413958924","quest_id":33}'
scripts/rpc.sh interact.sell '{"npc":"17370798829413958925","junk":true}'
```

| Method | Params | Result |
| --- | --- | --- |
| `loot` | `guid` (corpse or chest) | Job: walk up, take the money and every free item, release; result `money`, `items`, and `problems` (full bags, roll or master-loot items) |
| `talk` | `guid` | Job: walk up and open the NPC's window (gossip, quest list, quest details, or vendor) |
| `dialog` | — | The open window: gossip `options` and `quests`, quest `details`, the hand-in `progress` screen, `reward` choices, or `vendor` items, with item names |
| `select` | `index`, `code` | Pick a gossip option; returns the next dialog |
| `accept_quest` | `npc`, `quest_id` | Job: open the quest, accept it, and confirm it reached the quest log |
| `turn_in` | `npc`, `quest_id`, `reward_index` | Job: hand in, request the reward, and choose one (by default the choice that sells for the most); result `xp`, `money`, `reward` |
| `quest_givers` | — | Nearby quest givers and their markers: `available`, `reward`, `incomplete`, `low_level_available`, ... |
| `quest_log` | — | Quests with objective counters, plus titles and objectives for quests seen this session |
| `vendor`, `sell`, `buy`, `repair` | `guid` or `npc`; sell takes `junk` or `items`; buy takes `item_id`, `count` | Jobs for vendor windows |
| `use` | `guid` | Job: walk up and use a game object such as a quest object or door |
| `job`, `wait`, `cancel`, `events` | as in movement | Events: `quest_progress`, `quest_objectives_complete`, `quest_completed`, `quest_invalid`, `quest_failed`, `item_received`, `inventory_error`, `sell_failed`, `buy_failed` |

A questing loop: `quest_givers`, then `accept_quest` at an `available` giver,
read the objectives in `quest_log`, fight and loot (watching `quest_progress`
events), and `turn_in` at a giver showing `reward`.

- **Quest text.** Titles and objectives come from the quest window, so they
  are known for quests accepted in the current session; quests accepted
  earlier show IDs and objective counters only.
- **Selling** has no success packet, so `sell` reports failures from the
  server and computes `copper` from the money change. `buy` counts purchases;
  each purchase yields the vendor's stack size.
- Server refusals are reported with AzerothCore's own reason names, such as
  `too_far`, `bag_full`, `quest_already_done`, or `not_enought_money` (sic).

## Using agent

`agent` is a read-only briefing layer. It calls the other modules in parallel
and returns one prioritized report, so an LLM can understand its situation in
a single call. It makes no decisions; your agent still acts through the other
modules.

```sh
scripts/rpc.sh agent.observe
scripts/rpc.sh agent.observe '{"cursor":"combat=12;interact=3;movement=40;world=97","format":"text"}'
scripts/rpc.sh agent.events '{"cursor":"combat=12;interact=3;movement=40;world=97"}'
```

The `summary` for a mid-fight moment looks like this (generated by the test
suite):

```
Arlen, level 5 human warrior. HP 87/120, rage 25/100. XP 300/640. Money 1g 23s 45c.
Map 0 at (-8913.2, -136.7, 81.9), idle.
Auto-attacking Kobold Worker.
Threats: Kobold Worker (L3 hostile, 40/40 hp, targeting you, 14 yd).
combat.engage running: fighting Kobold Worker (40/40 hp, 14.0 yd).
interact.loot succeeded 5s ago: looted 37 copper and 1 item stacks from Kobold Vermin.
Nearby within 40 yd: Kobold Vermin (lootable, 6 yd); Marshal Dughan (quest reward, 38 yd); Young Wolf (L2 hostile, 30 yd); Bob (player L12 night elf druid, 25 yd); +1 more.
Quests: Wolves Across the Border (progress 3); Kobold Camp Cleanup (complete, turn in).
Since last look: killed Kobold Vermin for 45 xp.
```

| Method | Params | Result |
| --- | --- | --- |
| `observe` | `radius` (40), `limit` (8), `cursor`, `format` (`both`, `text`, or `json`), `skip_markers` | `summary`, plus `self`, `movement`, `combat`, `dialog`, `quests`, ranked `nearby`, `counts`, `jobs`, `events`, the next `cursor`, `more`, and `errors` |
| `events` | `cursor`, `limit` (per module, default 100), `verbose` | Events from every module merged in time order, with the next `cursor` |

- **Use it once per turn.** Call `observe`, act through the other modules,
  then `observe` again with the returned `cursor` so each event appears once.
  `"format":"text"` is the cheapest option for an LLM's context window.
- **Ranking.** Threats come first (units targeting or attacking you), then
  lootable corpses, quest givers with available or turn-in markers, attackable
  hostiles, NPC services, players, and useful objects such as chests. Ambient
  creatures are counted, not listed.
- **Read-only.** `agent` subscribes to no packets and sends none. The one side
  effect is the quest-marker lookup, which makes `interact` send a status query
  of the kind the real client sends constantly; `skip_markers` turns it off.
- **Partial results.** Every section has its own 3 s timeout. A slow or failing
  module drops only its section, listed in `errors` and on the summary's
  `Unavailable` line.
- **Cursors** are opaque per-module positions; pass them back unchanged.
  Without one, `observe` returns the 10 newest events. Diagnostics such as
  `bad_packet` appear only in `events` with `verbose`.
- **Requirements.** agent-wow refuses to start a module whose `requires` are
  not all installed, so `agent` currently needs movement, world, combat, and
  interact. Chat messages join the briefing when the `chat` module exists.

## Driving a character with a local model

`scripts/bridge.py` connects a llama.cpp `llama-server` (its OpenAI-compatible
endpoint) to agent-wow, using only Python's standard library.

```sh
python3 scripts/bridge.py --goal "Travel to Stormwind, then log out" \
  --llm-url http://localhost:9931/v1/chat/completions
```

Each turn it observes with `agent.observe` (or `world`, `movement`, and
`combat` calls when `agent` is not installed), shows the model a briefing in
which nearby units have short handles (`e1`, `e2`, ...), and asks for one action
as JSON constrained by a schema whose method list is exactly the installed
actions. It resolves handles and town names (from AzerothCore's teleport
table) before calling agent-wow, waits for jobs itself in short polls, breaks
off when the character is attacked, and keeps a one-line memory of each
outcome. Useful options: `--max-steps`, `--radius`, `--nearby`, `--memory`,
`--pace`, `--no-schema` (for servers without JSON-schema support),
`--logout-on-finish`, `--log transcript.jsonl`, and `--verbose`.

If the bridge gives up (the model or its server fails five times in a row,
agent-wow stops answering, the turns run out, or an unexpected error occurs),
it stops the character and logs out. The server refuses a logout during
combat, while falling, or while dueling, so the bridge retries every 5 s for
up to `--logout-timeout` seconds (default 120). `--no-logout-on-give-up` leaves
the character in the world instead. Exit codes: 0 finished, 1 gave up, 130
interrupted with Ctrl+C (which stops the character but stays logged in).

## Conventions shared by all modules

- **Jobs.** agent-wow cuts off any call after 30 s, so long actions return a job
  (`id`, `state`: `running`, `succeeded`, `failed`, `canceled`). Poll with `job`
  or block with `wait`. Starting a job cancels the module's previous one.
- **Events.** Each module keeps a bounded log; pass the returned `next` as
  `since` to read only new events.
- **JSON.** agent-wow converts protobuf to JSON: field names come back in
  lowerCamelCase (`runSpeed`), 64-bit values such as GUIDs are strings, and
  fields equal to zero or false are omitted.
- **Session safety.** In agent-wow a packet handler error, a full packet queue,
  or any call returning gRPC `Unavailable` ends the whole session. Packet
  handlers here never return errors (malformed packets become `bad_packet`
  events), recover from panics, and do no blocking work; `kit.Safe` rewrites
  `Unavailable` before it can escape a module.

## Development

Requires Go 1.27.1+ and protoc.

```sh
make tools   # protoc-gen-go v1.36.10, protoc-gen-go-grpc v1.5.1 into ./bin
make sync    # copy shared code into modules, regenerate bindings and module.pb
make test
```

- `shared/` is the source of truth for code used by every module: `src/wow`
  (packet codecs verified against AzerothCore source), `src/kit` (socket
  server, inter-module calls, jobs, event logs, fake session), `src/kittest`
  (validates a module with agent-wow's own manifest loader), and `kit.proto`.
  `scripts/sync.sh` copies them into each module, because agent-wow builds each
  module from its own directory. Edit `shared/`, never the synced copies.
- Dependent modules carry copies of their dependencies' `.proto` files so
  `InvokeModule` requests match the target's message types exactly.
- Tables generated from AzerothCore sources: `faction_gen.go` (from
  `data/sql/base/db_world/factiontemplate_dbc.sql`, `scripts/genfaction.py`),
  `spellrank_gen.go` (from `spell_ranks.sql`, `scripts/genspellrank.py`), and
  `spellresult_gen.go` (from `src/server/shared/SharedDefines.h`,
  `scripts/genspellresult.py`), and `enums_gen.go` (loot, inventory, vendor,
  and quest result codes, `scripts/genenums.py`). Run `gofmt -w` on the
  output after regenerating.
