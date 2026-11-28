#!/usr/bin/env python3
"""Drive an agent-wow character with a local LLM served by llama.cpp's llama-server.

Each turn the bridge:
  1. observes the game (agent.observe, or world/combat/movement calls without the agent module),
  2. shows the model a compact briefing in which nearby units have short handles (e1, e2, ...),
  3. asks for one action as schema-constrained JSON,
  4. validates it, resolves handles and place names, and calls agent-wow's JSON-RPC API,
  5. waits for long-running jobs itself, stopping early if the character is attacked,
  6. keeps a one-line memory of each outcome for the following turns.

Built for the agent-wow core modules: movement, world, combat, interact, and agent
(optional but recommended). Needs Python 3.9+ and nothing else.

    agent-wow char play <name>                      # in another terminal
    python3 bridge.py --goal "Travel to Stormwind, then log out"

If the bridge gives up (the model or its server keeps failing, agent-wow stops
answering, the turns run out, or an unexpected error occurs), it logs the
character out, retrying while the server refuses, for example during combat.
Pass --no-logout-on-give-up to stay logged in instead.
Exit codes: 0 finished, 1 gave up, 130 interrupted with Ctrl+C.
"""

from __future__ import annotations

import argparse
import collections
import dataclasses
import json
import re
import sys
import time
import traceback
import urllib.error
import urllib.request

# Towns and zones from AzerothCore's game_tele table (the .tele destinations), as
# (name, map, x, y, z). Map 0 is the Eastern Kingdoms, 1 Kalimdor, 530 Outland and
# the blood elf and draenei zones.
LANDMARKS = [
    ("Northshire Valley", 0, -8921.1, -119.1, 82.2), ("Northshire Vineyards", 0, -9076.5, -344.7, 73.5),
    ("Goldshire", 0, -9448.5, 68.2, 56.3), ("Elwynn Forest", 0, -9617.1, -288.9, 57.3),
    ("Stormwind", 0, -8833.4, 628.6, 94.0), ("Stormwind Keep", 0, -8452.0, 346.9, 120.9),
    ("Stormwind Harbor", 0, -8419.3, 1212.1, 5.2), ("Westfall", 0, -10235.2, 1222.5, 43.6),
    ("Sentinel Hill", 0, -10624.5, 1096.7, 33.8), ("Redridge Mountains", 0, -9551.8, -2204.7, 93.5),
    ("Lakeshire", 0, -9266.6, -2188.8, 64.1), ("Duskwood", 0, -10898.3, -364.8, 39.3),
    ("Darkshire", 0, -10573.0, -1182.5, 28.0), ("Booty Bay", 0, -14297.2, 531.0, 8.8),
    ("Coldridge Valley", 0, -6231.8, 333.0, 383.2), ("Kharanos", 0, -5597.3, -483.4, 397.0),
    ("Dun Morogh", 0, -5451.6, -657.0, 392.7), ("Gate of Ironforge", 0, -5040.5, -814.8, 495.1),
    ("Ironforge", 0, -4918.9, -940.4, 501.6), ("Loch Modan", 0, -5202.9, -2855.2, 336.8),
    ("Menethil Harbor", 0, -3769.3, -744.3, 8.0), ("Southshore", 0, -853.2, -533.5, 10.0),
    ("Tarren Mill", 0, -34.1, -923.4, 54.6), ("Deathknell", 0, 1843.5, 1590.0, 93.3),
    ("Brill", 0, 2259.2, 290.4, 34.1), ("Tirisfal Glades", 0, 2036.0, 161.3, 33.9),
    ("Tirisfal Glades Zeppelin", 0, 2063.3, 273.6, 94.1), ("Undercity", 0, 1584.1, 240.3, -52.2),
    ("Shadowglen", 1, 10334.0, 833.9, 1326.1), ("Dolanaar", 1, 9848.4, 967.0, 1306.4),
    ("Teldrassil", 1, 10111.3, 1557.7, 1324.3), ("Darnassus", 1, 9949.6, 2284.2, 1341.4),
    ("Auberdine", 1, 6501.4, 481.6, 6.3), ("Astranaar", 1, 2676.2, -422.9, 107.1),
    ("Valley of Trials", 1, -601.3, -4296.8, 37.8), ("Razor Hill", 1, 326.8, -4706.6, 15.4),
    ("Durotar", 1, 1007.8, -4446.2, 11.2), ("Durotar Zeppelin", 1, 1341.0, -4638.6, 53.5),
    ("Orgrimmar", 1, 1629.8, -4373.6, 31.6), ("The Crossroads", 1, -452.8, -2650.8, 95.5),
    ("The Barrens", 1, 884.5, -3548.4, 91.9), ("Ratchet", 1, -956.7, -3754.7, 5.3),
    ("Camp Narache", 1, -2919.3, -264.5, 53.6), ("Bloodhoof Village", 1, -2240.9, -399.2, -9.4),
    ("Mulgore", 1, -2192.6, -736.3, -13.3), ("Thunder Bluff", 1, -1277.4, 124.8, 131.3),
    ("Sunstrider Isle", 530, 10331.1, -6235.4, 26.8), ("Falconwing Square", 530, 9514.3, -6822.1, 16.5),
    ("Silvermoon City", 530, 9487.7, -7279.2, 14.3), ("Ammen Vale", 530, -4021.4, -13582.1, 54.7),
    ("Azure Watch", 530, -4190.9, -12516.5, 44.5), ("The Exodar", 530, -3965.7, -11653.6, -138.8),
    ("Shattrath", 530, -1838.2, 5301.8, -12.4),
]
MAP_NAMES = {0: "Eastern Kingdoms", 1: "Kalimdor", 530: "Outland", 571: "Northrend"}


@dataclasses.dataclass(frozen=True)
class Action:
    """One method the model may choose."""

    name: str
    example: str
    doc: str
    required: tuple = ()
    job: bool = False  # returns a job the bridge waits on
    wait: float = 60.0  # seconds to wait before reporting "still running"
    interruptible: bool = False  # stop waiting when the character is attacked
    info: bool = False  # show the full result to the model once

    @property
    def module(self) -> str:
        return self.name.split(".", 1)[0]


ACTIONS = [
    Action("movement.move_to", '{"place": "Goldshire"} | {"path": ["Goldshire", "Stormwind"]} | {"target": "e3"} | {"x": -9448.5, "y": 68.2, "z": 56.3}',
           "Walk in straight lines to a place, along a path of places or points, or up to a unit. Optional within (yards).",
           job=True, wait=300, interruptible=True),
    Action("movement.stop", "{}", "Stop walking."),
    Action("combat.engage", '{"guid": "e1"} | {"guid": "e1", "rotation": [78]}',
           "Fight a unit until it dies: approach, face, auto-attack, and cast the rotation (spell IDs) when ready.",
           ("guid",), job=True, wait=120),
    Action("combat.cast", '{"spell_id": 6673} | {"spell_id": 133, "target": "e1"}', "Cast one spell; omit target for self-casts.", ("spell_id",)),
    Action("combat.stop_attack", "{}", "Stop fighting."),
    Action("combat.revive", "{}", "When dead: release the spirit, run back to the corpse, and resurrect.", job=True, wait=300),
    Action("combat.spells", "{}", "List known spell IDs, ranks, and cooldowns.", info=True),
    Action("interact.loot", '{"guid": "e2"}', "Loot a corpse or chest marked lootable.", ("guid",), job=True, interruptible=True),
    Action("interact.talk", '{"guid": "e4"}', "Open an NPC's window (gossip, quests, or vendor); it appears in the next briefing.",
           ("guid",), job=True, interruptible=True),
    Action("interact.select", '{"index": 0}', "Choose an option in the open gossip window.", ("index",), info=True),
    Action("interact.accept_quest", '{"npc": "e4", "quest_id": 33}', "Accept a quest from a quest giver.", ("npc", "quest_id"), job=True),
    Action("interact.turn_in", '{"npc": "e4", "quest_id": 33}', "Hand in a completed quest; the most valuable reward is chosen unless reward_index is given.",
           ("npc", "quest_id"), job=True),
    Action("interact.quest_log", "{}", "Quests with objectives and progress.", info=True),
    Action("interact.dialog", "{}", "Read the open NPC window again.", info=True),
    Action("interact.sell", '{"npc": "e5", "junk": true}', "Sell all poor-quality items to a vendor.", ("npc",), job=True),
    Action("interact.buy", '{"npc": "e5", "item_id": 159, "count": 5}', "Buy from a vendor.", ("npc", "item_id"), job=True),
    Action("interact.repair", '{"guid": "e5"}', "Repair all items at a repair NPC.", ("guid",), job=True),
    Action("interact.use", '{"guid": "e6"}', "Use a game object such as a quest object or door.", ("guid",), job=True),
    Action("world.inventory", "{}", "Bags, equipped items, free slots, and money.", info=True),
    Action("bridge.find_place", '{"name": "Stormwind"}', "Look up a town or zone's coordinates.", ("name",), info=True),
    Action("bridge.wait", '{"seconds": 10}', "Do nothing for a while (or keep waiting for a running action), then look again."),
    Action("bridge.finish", '{"summary": "Reached Stormwind and logged out."}', "Stop playing: the goal is done or cannot be done.", ("summary",)),
    Action("session.logout", "{}", "Log out and end the session. Only when the goal asks for it."),
]

SYSTEM_PROMPT = """You play World of Warcraft (version 3.3.5a) by choosing one action at a time for your character.

GOAL: {goal}

Every turn you get a briefing: your character, running actions, nearby units and objects with handles (e1, e2, ...), any open NPC window, quests, and what happened since your last turn. Reply with exactly one JSON object and nothing else:
{{"thought": "<one short sentence>", "method": "<action>", "params": {{...}}}}

ACTIONS:
{actions}

RULES:
- Name units and objects by their handle from the latest briefing, for example {{"guid": "e2"}}. Handles change every turn.
- Long actions (walking, fighting, looting, talking, quests) run until they finish; you see the result next turn. Do not repeat an action that is still running; use bridge.wait.
- Walking goes in straight lines. For long trips give a path of towns from bridge.find_place. Maps: 0 Eastern Kingdoms, 1 Kalimdor, 530 Outland. You cannot walk to another map.
- Fight with combat.engage, then loot corpses marked lootable with interact.loot. If you are dead or a ghost, use combat.revive.
- Quests: accept at givers marked "quest: available", watch progress in the quest log, and turn in at givers marked "quest: reward".
- If an action fails, read the reason and try something different.
- Log out only if the goal says so. Use bridge.finish when the goal is done or impossible.

EXAMPLE:
{{"thought": "A hostile kobold is attacking me, so I fight back.", "method": "combat.engage", "params": {{"guid": "e1"}}}}
"""

PROBES = {  # module -> a cheap, harmless call that only succeeds if it is installed
    "movement": ("movement.state", {}),
    "world": ("world.self", {}),
    "combat": ("combat.status", {}),
    "interact": ("interact.dialog", {}),
    "agent": ("agent.observe", {"format": "text", "limit": 1, "skip_markers": True}),
}
INTERRUPTS = {"attacked", "died", "map_changed", "teleported", "control_lost"}
SUMMARY_SKIP = ("Threats:", "Nearby within", "Nothing notable", "Open window:")
THINK = re.compile(r"<think>.*?</think>", re.S | re.I)
# Why AzerothCore refuses a logout (WorldSession::HandleLogoutRequestOpcode).
LOGOUT_REFUSALS = {1: "in combat", 2: "dueling, frozen, or blocked by AFK rules", 3: "jumping or falling"}
LOGOUT_RETRY_SECONDS = 5


# ---- transport ----

class Unreachable(Exception):
    """A server did not answer at all."""


class HttpError(Exception):
    def __init__(self, status: int, body: str):
        super().__init__(f"HTTP {status}: {body}")
        self.status = status


class RpcError(Exception):
    def __init__(self, code: int, message: str, data=None):
        super().__init__(message)
        self.code, self.message, self.data = code, message, data if isinstance(data, dict) else {}

    def brief(self) -> str:
        msg = self.data.get("grpc_message") or self.message
        st = self.data.get("grpc_status")
        return f"{msg} ({st})" if st and st != "OK" else msg

    @property
    def missing(self) -> bool:
        """The method or module does not exist."""
        st = self.data.get("grpc_status", "")
        return self.code == -32601 or st == "Unimplemented" or (
            "not found" in self.message.lower() and ("method" in self.message.lower() or "module" in self.message.lower()))


class ActionError(Exception):
    """The model's reply cannot be carried out as written."""


class GiveUp(Exception):
    """The bridge cannot keep playing; it logs the character out unless told not to."""


def refusal_reason(e: RpcError) -> str:
    """Why the server refused a logout, in words."""
    reason = e.data.get("reason")
    return LOGOUT_REFUSALS.get(reason, f"reason {reason}") if reason else e.brief()


def post_json(url: str, payload: dict, timeout: float):
    req = urllib.request.Request(url, data=json.dumps(payload).encode(), headers={"Content-Type": "application/json"}, method="POST")
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            body = resp.read()
    except urllib.error.HTTPError as e:
        raise HttpError(e.code, e.read().decode("utf-8", "replace")[:400]) from None
    except OSError as e:  # refused, reset, timed out
        raise Unreachable(f"{url}: {getattr(e, 'reason', e)}") from None
    return json.loads(body) if body else None


class AgentWow:
    """JSON-RPC 2.0 client for `agent-wow char play` (POST /rpc)."""

    def __init__(self, url: str):
        self.url, self.next_id = url, 1

    def call(self, method: str, params: dict | None = None, timeout: float = 35):
        body = {"jsonrpc": "2.0", "id": self.next_id, "method": method}  # an id is required: no id means no reply
        self.next_id += 1
        if params:
            body["params"] = params  # session.logout rejects any params
        try:
            data = post_json(self.url, body, timeout)
        except HttpError as e:
            raise RpcError(-32000, str(e)) from None
        if not isinstance(data, dict):
            raise RpcError(-32000, "empty response")
        if data.get("error"):
            err = data["error"]
            raise RpcError(err.get("code", -32000), err.get("message", "error"), err.get("data"))
        return data.get("result")


class Llm:
    """Chat completions against llama-server's OpenAI-compatible endpoint."""

    MODES = ("json_schema", "json_object", "plain")

    def __init__(self, cfg, schema: dict):
        self.cfg, self.schema = cfg, schema
        self.mode = 2 if cfg.no_schema else 0

    def complete(self, system: str, user: str) -> str:
        while True:
            payload = {"model": self.cfg.model, "temperature": self.cfg.temperature, "max_tokens": self.cfg.max_tokens,
                       "stream": False, "cache_prompt": True,  # llama-server reuses the cached system prompt
                       "messages": [{"role": "system", "content": system}, {"role": "user", "content": user}]}
            mode = self.MODES[self.mode]
            if mode == "json_schema":
                payload["response_format"] = {"type": "json_schema", "json_schema": {"name": "action", "schema": self.schema}}
            elif mode == "json_object":
                payload["response_format"] = {"type": "json_object", "schema": self.schema}
            try:
                data = post_json(self.cfg.llm_url, payload, self.cfg.llm_timeout)
            except HttpError as e:
                if self.mode < 2 and e.status in (400, 422, 500, 501):
                    self.mode += 1
                    log(f"llama-server refused response_format {mode} ({e}); trying {self.MODES[self.mode]}")
                    continue
                raise
            msg = (data.get("choices") or [{}])[0].get("message") or {}
            return THINK.sub("", msg.get("content") or "").strip()


# ---- parsing and rendering ----

def extract_json(text: str) -> dict:
    """Return the first JSON object in text, tolerating prose and code fences."""
    dec = json.JSONDecoder()
    for i, ch in enumerate(text):
        if ch == "{":
            try:
                obj, _ = dec.raw_decode(text[i:])
            except ValueError:
                continue
            if isinstance(obj, dict):
                return obj
    raise ActionError("no JSON object found")


def find_places(name: str, limit: int = 5) -> list:
    key = re.sub(r"[^a-z0-9]", "", str(name).lower())
    if not key:
        return []
    norm = [(re.sub(r"[^a-z0-9]", "", p[0].lower()), p) for p in LANDMARKS]
    return ([p for k, p in norm if k == key] + [p for k, p in norm if key in k and k != key])[:limit]


def money(c) -> str:
    c = int(c or 0)
    g, s = c // 10000, c // 100 % 100
    return f"{g}g {s}s {c % 100}c" if g else f"{s}s {c % 100}c" if s else f"{c}c"


def words(s) -> str:
    return str(s or "").replace("_", " ")


def label(e: dict, marker: str | None = None) -> str:
    kind = e.get("kind", "creature")
    if kind == "player":
        parts = [f"player L{e.get('level', 0)} {words(e.get('race'))} {words(e.get('class'))}".strip()]
    elif kind == "gameobject":
        parts = [words(e.get("objectType") or "object")]
    elif kind == "corpse":
        parts = ["corpse"]
    else:
        level = f"L{e['level']} " if e.get("level") else ""
        parts = [f"{level}{e.get('reaction', 'unknown')}"]
    if e.get("dead"):
        parts.append("dead")
    elif e.get("maxHealth"):
        parts.append(f"{e.get('health', 0)}/{e['maxHealth']} hp")
    for flag, text in (("lootable", "lootable"), ("targetingMe", "targeting you"), ("tappedByOther", "tapped by another player")):
        if e.get(flag):
            parts.append(text)
    if e.get("attackable") and not e.get("dead") and e.get("reaction") != "hostile":
        parts.append("attackable")
    roles = [words(r) for r in e.get("roles") or [] if r != "gossip"]
    if roles:
        parts.append(", ".join(roles))
    if marker:
        parts.append(f"quest: {words(marker)}")
    parts.append(f"{e.get('distance', 0):.0f} yd")
    return f"{e.get('name') or 'unnamed ' + kind} ({', '.join(parts)})"


def rank(e: dict, attackers: set, markers: dict) -> tuple:
    """Order like the agent module: threats, loot, quests, hostiles, services, players, objects."""
    alive, guid = not e.get("dead"), str(e.get("guid"))
    if alive and e.get("reaction") != "friendly" and (e.get("targetingMe") or guid in attackers):
        tier = 0
    elif e.get("lootable"):
        tier = 1
    elif markers.get(guid, "") in ("available", "available_rep", "reward", "reward2", "reward_rep"):
        tier = 2
    elif alive and e.get("attackable") and e.get("reaction") == "hostile":
        tier = 3
    elif [r for r in e.get("roles") or [] if r != "gossip"]:
        tier = 4
    elif e.get("kind") == "player":
        tier = 5
    elif e.get("kind") == "gameobject" and e.get("objectType") in ("chest", "goober", "quest_giver"):
        tier = 6
    else:
        tier = 7
    return tier, e.get("distance", 0)


class Briefing:
    """One observation rendered for the model, with handles for units."""

    def __init__(self):
        self.text, self.handles, self.by_guid = "", {}, {}
        self.map, self.ready, self.dead = None, True, False

    def add(self, e: dict) -> str:
        guid = str(e.get("guid", ""))
        if guid not in self.by_guid:
            self.by_guid[guid] = f"e{len(self.handles) + 1}"
            self.handles[self.by_guid[guid]] = e
        return self.by_guid[guid]

    def name_of(self, guid) -> str:
        h = self.by_guid.get(str(guid))
        return f"{h} {self.handles[h].get('name') or 'unit'}" if h else f"unit {guid}"

    def find(self, ref: str) -> dict | None:
        """A unit by handle or (nearest) name."""
        ref = str(ref).strip()
        if re.fullmatch(r"[eE]\d+", ref):
            return self.handles.get(ref.lower())
        low = ref.lower()
        found = [e for e in self.handles.values() if (e.get("name") or "").lower() == low] or \
                [e for e in self.handles.values() if low and low in (e.get("name") or "").lower()]
        return min(found, key=lambda e: e.get("distance", 0)) if found else None


def render_dialog(d: dict, b: Briefing) -> str:
    kind, who = d.get("kind", "none"), b.name_of(d.get("npc"))
    lines = []
    if kind in ("gossip", "quest_list"):
        lines.append(f"OPEN WINDOW: {who} ({words(kind)}){' - ' + d['greeting'] if d.get('greeting') else ''}")
        lines += [f"  option [{o.get('index', 0)}] {o.get('text', '')}" for o in d.get("options") or []]
        lines += [f"  quest {q.get('questId')}: {q.get('title', '')} (level {q.get('level', '?')})" for q in d.get("quests") or []]
        if d.get("options"):
            lines.append('  Pick an option with interact.select {"index": N}; take a quest with interact.accept_quest.')
    elif kind == "quest_details":
        q = d.get("details") or {}
        lines.append(f"OPEN WINDOW: {who} offers quest {q.get('questId')}: {q.get('title', '')}. Objectives: {q.get('objectives', '')}")
    elif kind == "quest_progress":
        q = d.get("progress") or {}
        need = ", ".join(f"{i.get('count', 1)}x {i.get('name') or i.get('entry')}" for i in q.get("required") or [])
        lines.append(f"OPEN WINDOW: hand-in for quest {q.get('questId')}: {q.get('title', '')}; "
                     f"{'complete' if q.get('completable') else 'not complete yet'}{'; needs ' + need if need else ''}")
    elif kind == "quest_reward":
        q = d.get("reward") or {}
        choices = "; ".join(f"[{i}] {c.get('name') or c.get('entry')}" for i, c in enumerate(q.get("choices") or []))
        lines.append(f"OPEN WINDOW: reward for quest {q.get('questId')}: {q.get('title', '')}{'; choices ' + choices if choices else ''}")
    elif kind == "vendor":
        lines.append(f"OPEN WINDOW: {who} sells:")
        lines += [f"  item {v.get('entry')} {v.get('name') or '?'} for {money(v.get('price'))}" for v in (d.get("vendor") or [])[:15]]
    return "\n".join(lines)


def compact(obj, limit: int = 900) -> str:
    text = json.dumps(obj, separators=(",", ":"), ensure_ascii=False)
    return text if len(text) <= limit else text[:limit] + "...(truncated)"


def log(msg: str) -> None:
    print(msg, flush=True)


# ---- the bridge ----

class Bridge:
    def __init__(self, cfg):
        self.cfg = cfg
        self.rpc = AgentWow(cfg.rpc_url)
        self.modules: set = set()
        self.actions: dict = {}
        self.cursor = ""
        self.memory = collections.deque(maxlen=cfg.memory)
        self.last_detail = ""
        self.pending = None  # (module, job) still running after we stopped waiting
        self.done = ""
        self.turn = 0
        self.transcript = open(cfg.log, "a", encoding="utf-8") if cfg.log else None

    # -- setup --

    def connect(self) -> None:
        for attempt in range(30):
            try:
                self.probe()
                break
            except Unreachable as e:
                if attempt == 0:
                    log(f"waiting for agent-wow at {self.cfg.rpc_url} ({e}); is `agent-wow char play` running?")
                time.sleep(2)
        else:
            raise SystemExit("agent-wow is not reachable")
        self.actions = {a.name: a for a in ACTIONS if a.module in self.modules | {"bridge", "session"}}
        if "world" not in self.modules:
            raise SystemExit("the world module is required; install the agent-wow core modules")
        log(f"modules: {', '.join(sorted(self.modules))}; {len(self.actions)} actions available")
        if "movement" in self.modules:
            deadline = time.monotonic() + 120
            while time.monotonic() < deadline:
                try:
                    if (self.rpc.call("movement.state") or {}).get("ready"):
                        break
                except RpcError:
                    break
                log("waiting for the character to enter the world")
                time.sleep(2)

    def probe(self) -> None:
        for module, (method, params) in PROBES.items():
            try:
                self.rpc.call(method, params)
                self.modules.add(module)
            except RpcError as e:
                if not e.missing:  # installed, just unhappy right now
                    self.modules.add(module)

    def system_prompt(self) -> str:
        lines = [f"- {a.name} {a.example}: {a.doc}" for a in self.actions.values()]
        return SYSTEM_PROMPT.format(goal=self.cfg.goal, actions="\n".join(lines))

    # -- observing --

    def observe(self) -> Briefing:
        b = Briefing()
        if "agent" in self.modules:
            obs = self.rpc.call("agent.observe", {"cursor": self.cursor, "format": "both", "radius": self.cfg.radius,
                                                  "limit": self.cfg.nearby, "skip_markers": True})
            self.cursor = obs.get("cursor", self.cursor)
            counts = obs.get("counts") or {}
            markers = self.quest_markers(counts.get("questGivers", 0))
            lines = [ln for ln in (obs.get("summary") or "").splitlines() if not ln.startswith(SUMMARY_SKIP)]
            me, mv = obs.get("self") or {}, obs.get("movement") or {}
            nearby, hidden = obs.get("nearby") or [], counts.get("total", 0) - len(obs.get("nearby") or [])
            dialog = obs.get("dialog")
        else:
            me, mv, nearby, markers, lines, dialog, hidden = self.observe_modules()
        b.map, b.ready = mv.get("map", me.get("map", 0)), bool(mv.get("ready", True))
        b.dead = bool(me.get("dead") or me.get("ghost"))
        for e in nearby:
            b.add(e)
        for guid, giver in markers.items():  # givers beyond the listed few still get handles
            if guid not in b.by_guid:
                b.add({"guid": guid, "name": giver.get("name"), "kind": "creature", "reaction": "friendly", "roles": ["quest_giver"],
                       "distance": giver.get("distance", 0), "x": giver.get("x", 0), "y": giver.get("y", 0), "z": giver.get("z", 0)})
        if b.handles:
            lines.append("NEARBY (refer to them by handle):")
            lines += [f"  {h} {label(e, (markers.get(str(e.get('guid'))) or {}).get('status'))}" for h, e in b.handles.items()]
            if hidden > 0:
                lines.append(f"  (+{hidden} more ambient units not listed)")
        else:
            lines.append("NEARBY: nothing notable.")
        if dialog and dialog.get("kind") not in (None, "none"):
            lines.append(render_dialog(dialog, b))
        b.text = "\n".join(lines)
        return b

    def quest_markers(self, givers: int) -> dict:
        if givers <= 0 or "interact" not in self.modules:
            return {}
        try:
            res = self.rpc.call("interact.quest_givers") or {}
        except RpcError:
            return {}
        return {str(q.get("guid")): q for q in res.get("questGivers") or []}

    def observe_modules(self):
        """Briefing without the agent module, from world, movement, combat, and interact."""
        def get(method, params=None, need=None):
            if need and need not in self.modules:
                return {}
            try:
                return self.rpc.call(method, params) or {}
            except RpcError as e:
                lines.append(f"Unavailable: {method}: {e.brief()}")
                return {}
        lines: list = []
        me = get("world.self")
        mv = get("movement.state", need="movement")
        cs = get("combat.status", need="combat")
        near = get("world.nearby", {"radius": self.cfg.radius, "limit": 60}).get("entities") or []
        dialog = get("interact.dialog", need="interact")
        markers = self.quest_markers(sum(1 for e in near if "quest_giver" in (e.get("roles") or [])))
        attackers = {str(g) for g in cs.get("attackers") or []}
        near.sort(key=lambda e: rank(e, attackers, {g: m.get("status", "") for g, m in markers.items()}))
        shown = [e for e in near if rank(e, attackers, {g: m.get("status", "") for g, m in markers.items()})[0] < 7][:self.cfg.nearby]
        power = f", {words(me.get('powerType'))} {me.get('power', 0)}/{me['maxPower']}" if me.get("maxPower") else ""
        lines.insert(0, f"{me.get('name', 'You')}, level {me.get('level', 0)} {words(me.get('race'))} {words(me.get('class'))}. "
                        f"HP {me.get('health', 0)}/{me.get('maxHealth', 0)}{power}. XP {me.get('xp', 0)}/{me.get('nextLevelXp', 0)}. "
                        f"Money {money(me.get('money'))}.")
        if me.get("dead") or me.get("ghost"):
            lines.insert(1, "You are dead: use combat.revive.")
        if mv:
            lines.append(f"Map {mv.get('map', 0)} at ({mv.get('x', 0):.1f}, {mv.get('y', 0):.1f}, {mv.get('z', 0):.1f}), {mv.get('phase', 'idle')}.")
        if cs.get("autoAttacking"):
            lines.append("Auto-attacking.")
        return me, mv, shown, markers, lines, dialog, len(near) - len(shown)

    # -- deciding --

    def prompt(self, turn: int, b: Briefing) -> str:
        parts = [f"TURN {turn} of {self.cfg.max_steps}. GOAL: {self.cfg.goal}", "", b.text]
        if self.memory:
            parts += ["", "YOUR RECENT ACTIONS (oldest first):"] + [f"  {m}" for m in self.memory]
        if self.last_detail:
            parts += ["", "LAST RESULT:", self.last_detail]
        parts += ["", "Reply with one JSON object: {\"thought\": ..., \"method\": ..., \"params\": {...}}"]
        return "\n".join(parts)

    def parse(self, raw: str, b: Briefing):
        call = extract_json(raw)
        method = call.get("method") or call.get("action") or call.get("name")
        params = call.get("params") or call.get("arguments") or {}
        if not isinstance(params, dict):
            raise ActionError("params must be a JSON object")
        action = self.actions.get(str(method))
        if action is None:
            raise ActionError(f"unknown action {method!r}; choose one of the listed actions")
        return action, str(call.get("thought") or ""), self.prepare(action, params, b), params

    def prepare(self, action: Action, params: dict, b: Briefing) -> dict:
        p = dict(params)
        if action.name == "movement.move_to":
            return self.prepare_move(p, b)
        for key in action.required:  # accept a unit under any of the usual names
            if key in ("guid", "npc") and key not in p:
                for alt in ("guid", "npc", "target", "unit", "handle"):
                    if alt in p:
                        p[key] = p.pop(alt)
                        break
        for key in ("guid", "npc", "target"):
            if key in p:
                p[key] = self.unit(p[key], b)
        for key in ("spell_id", "quest_id", "item_id", "index", "count", "reward_index"):
            if key in p:
                try:
                    p[key] = int(p[key])
                except (TypeError, ValueError):
                    raise ActionError(f"{key} must be a number") from None
        missing = [k for k in action.required if k not in p]
        if missing:
            raise ActionError(f"{action.name} needs {', '.join(missing)}, for example {action.example}")
        return p

    def unit(self, ref, b: Briefing) -> str:
        if isinstance(ref, bool):
            raise ActionError("a unit reference must be a handle such as e1")
        if isinstance(ref, int) or str(ref).strip().isdigit():
            return str(ref).strip()
        e = b.find(str(ref))
        if e is None:
            raise ActionError(f"no unit {ref!r} in the latest briefing; use a handle listed under NEARBY")
        return str(e["guid"])

    def prepare_move(self, p: dict, b: Briefing) -> dict:
        out = {k: p[k] for k in ("within", "walk", "timeout_ms") if k in p}
        if "path" in p:
            if not isinstance(p["path"], list) or not p["path"]:
                raise ActionError("path must be a non-empty list of places or points")
            out["path"] = [dict(zip("xyz", self.point(v, b))) for v in p["path"]]
        elif "place" in p or "target" in p:
            out.update(zip("xyz", self.point(p.get("place") or p.get("target"), b)))
            if "target" in p and "within" not in out:
                out["within"] = 3
        elif all(k in p for k in "xyz"):
            out.update(zip("xyz", self.point(p, b)))
        else:
            raise ActionError("movement.move_to needs a place, a path, a target, or x, y, z")
        return out

    def point(self, v, b: Briefing) -> tuple:
        try:
            if isinstance(v, dict):
                return float(v["x"]), float(v["y"]), float(v["z"])
            if isinstance(v, (list, tuple)) and len(v) == 3:
                return tuple(float(c) for c in v)
        except (KeyError, TypeError, ValueError):
            raise ActionError("a point needs numeric x, y, z") from None
        ref = str(v).strip()
        places = [] if re.fullmatch(r"[eE]\d+", ref) else find_places(ref)  # places first: "Stormwind" is not a guard
        if not places:
            e = b.find(ref)
            if e is None:
                raise ActionError(f"unknown place or unit {ref!r}; use a handle or look places up with bridge.find_place")
            return float(e.get("x", 0)), float(e.get("y", 0)), float(e.get("z", 0))
        name, mp, x, y, z = places[0]
        if b.map is not None and mp != b.map:
            raise ActionError(f"{name} is on {MAP_NAMES.get(mp, mp)} (map {mp}) and you are on map {b.map}; take a boat, zeppelin, or portal")
        return x, y, z

    # -- acting --

    def execute(self, action: Action, params: dict, b: Briefing) -> str:
        """Run an action and return a one-line outcome; sets last_detail for info results."""
        if action.module == "bridge":
            return self.local(action, params, b)
        try:
            result = self.rpc.call(action.name, params, timeout=40 if action.name == "session.logout" else 35)
        except RpcError as e:
            if action.name == "session.logout":
                return f"failed: the server refused to log out ({refusal_reason(e)})"
            return f"failed: {e.brief()}"
        if action.name == "session.logout":
            self.done = "logged out"
            return "logged out"
        if action.job and isinstance(result, dict) and result.get("id"):
            job, note = self.wait_job(action.module, result, action.wait, action.interruptible)
            return self.job_outcome(job, note)
        if action.info:
            self.last_detail = self.render_info(action.name, result, b)
            return "shown below"
        return "done" if not result else compact(result, 200)

    def local(self, action: Action, p: dict, b: Briefing) -> str:
        if action.name == "bridge.find_place":
            places = find_places(p["name"])
            if not places:
                self.last_detail = f"No known place matches {p['name']!r}. Known places: " + ", ".join(n for n, mp, *_ in LANDMARKS if mp == b.map)
                return "no match"
            self.last_detail = "\n".join(f"{n} (map {mp}{', other map: unreachable on foot' if b.map is not None and mp != b.map else ''}): "
                                         f'{{"x": {x}, "y": {y}, "z": {z}}}' for n, mp, x, y, z in places)
            return f"found {len(places)}"
        if action.name == "bridge.finish":
            self.done = str(p["summary"])
            return "finished: " + self.done
        seconds = max(1.0, min(30.0, float(p.get("seconds", 10) or 10)))
        if self.pending:
            module, job = self.pending
            job, note = self.wait_job(module, job, seconds, True)
            return "kept waiting; " + self.job_outcome(job, note)
        time.sleep(seconds)
        return f"waited {seconds:.0f}s"

    def wait_job(self, module: str, job: dict, limit: float, interruptible: bool):
        """Long-poll the job in short steps so attacks can interrupt the wait."""
        deadline = time.monotonic() + limit
        watch = self.watch() if interruptible else None
        while job.get("state") == "running":
            left = deadline - time.monotonic()
            if left <= 0:
                self.pending = (module, job)
                return job, f"still running after {limit:.0f}s (use bridge.wait to keep waiting)"
            try:  # agent-wow cuts calls off at 30 s, so every wait stays short
                job = self.rpc.call(f"{module}.wait", {"id": job["id"], "timeout_ms": int(min(5.0, left) * 1000)})
            except RpcError as e:
                return job, f"lost track of the job: {e.brief()}"
            if job.get("state") == "running" and watch is not None:
                reason = self.interrupted(watch)
                if reason:
                    self.pending = (module, job)
                    return job, f"interrupted: {reason}; the action is still running"
        self.pending = None
        return job, None

    def watch(self) -> dict | None:
        try:
            if "agent" in self.modules:
                return {"cursor": (self.rpc.call("agent.events", {}) or {}).get("cursor", "")}
            if "combat" in self.modules:
                return {}
        except RpcError:
            pass
        return None

    def interrupted(self, watch: dict) -> str:
        try:
            if "cursor" in watch:
                res = self.rpc.call("agent.events", {"cursor": watch["cursor"]}) or {}
                watch["cursor"] = res.get("cursor", watch["cursor"])
                for e in res.get("events") or []:
                    hostile = e.get("type") == "targeted" and (e.get("data") or {}).get("reaction") != "friendly"
                    if e.get("type") in INTERRUPTS or hostile:
                        return e.get("text") or e.get("type")
                return ""
            if (self.rpc.call("combat.status") or {}).get("attackers"):
                return "you are under attack"
        except RpcError:
            pass
        return ""

    @staticmethod
    def job_outcome(job: dict, note: str | None) -> str:
        if note and job.get("state") == "running":
            return note
        text = job.get("error") or job.get("detail") or ""
        extra = ", ".join(f"{k}={v}" for k, v in (job.get("result") or {}).items() if k not in ("x", "y", "z", "guid") and v)
        return f"{job.get('state', '?')}: {text}" + (f" ({extra})" if extra else "")

    def render_info(self, method: str, r, b: Briefing) -> str:
        r = r or {}
        if method in ("interact.dialog", "interact.select"):
            return render_dialog(r, b) or "No NPC window is open."
        if method == "interact.quest_log":
            qs = r.get("quests") or []
            return "\n".join(f"quest {q.get('questId')}: {q.get('title') or '(title unknown)'} - "
                             f"{'complete, turn it in' if q.get('complete') else 'failed' if q.get('failed') else 'progress ' + ','.join(str(c) for c in q.get('counts') or [] if c) or 'in progress'}"
                             f"{'; objectives: ' + q['objectives'] if q.get('objectives') else ''}" for q in qs) or "The quest log is empty."
        if method == "combat.spells":
            return "Known spells: " + ", ".join(f"{s.get('id')}" + (f" (rank {s['rank']} of {s.get('firstRank')})" if s.get("rank") else "")
                                                 + (f" cooldown {s['cooldownMs'] // 1000}s" if s.get("cooldownMs") else "")
                                                 for s in r.get("spells") or []) + ". Names are not available; use IDs."
        if method == "world.inventory":
            items = r.get("items") or []
            gear = ", ".join(i.get("name") or str(i.get("entry")) for i in items if i.get("equipped"))
            bags = ", ".join(f"{i.get('name') or i.get('entry')} x{i.get('count', 1)} ({i.get('quality', '?')})" for i in items if not i.get("equipped"))
            return f"Money {money(r.get('money'))}; {r.get('freeSlots', 0)}/{r.get('totalSlots', 0)} bag slots free.\nEquipped: {gear or 'nothing'}\nCarried: {bags or 'nothing'}"
        return compact(r)

    def describe(self, action: Action, raw: dict, b: Briefing) -> str:
        bits = []
        for k, v in raw.items():
            if k in ("guid", "npc", "target", "unit", "handle"):
                e = b.find(str(v)) if not isinstance(v, (dict, list)) else None
                bits.append((e or {}).get("name") or str(v))
            elif k == "path" and isinstance(v, list):
                bits.append("via " + " > ".join(str(x) if not isinstance(x, dict) else f"({x.get('x')}, {x.get('y')})" for x in v))
            else:
                bits.append(f"{k}={v}" if k != "place" else str(v))
        return f"{action.name} {' '.join(bits)}".strip()

    # -- loop --

    def run(self) -> int:
        """Play until the goal is finished; returns the process exit code."""
        self.connect()  # setup failures exit without logging out: the bridge never took control
        try:
            self.loop()
        except GiveUp as e:
            return self.give_up(str(e))
        except Exception as e:  # a bug or an unexpected reply: stop rather than leave the character adrift
            traceback.print_exc()
            return self.give_up(f"unexpected error: {e!r}")
        if self.done != "logged out" and self.cfg.logout_on_finish:
            self.logout("the goal is finished")
        log(f"stopped after {self.turn} turns: {self.done}")
        return 0

    def give_up(self, reason: str) -> int:
        log(f"giving up after {self.turn} turns: {reason}")
        if self.done == "logged out":
            pass
        elif self.cfg.logout_on_give_up:
            self.logout("giving up")
        else:
            log("leaving the character logged in (--no-logout-on-give-up)")
        return 1

    def logout(self, why: str) -> bool:
        """Log out, retrying while the server refuses (in combat, falling, ...)."""
        log(f"logging out: {why}")
        self.stop()  # stop walking first; a falling character cannot log out
        deadline = time.monotonic() + self.cfg.logout_timeout
        while True:
            try:
                self.rpc.call("session.logout", timeout=40)  # the server's countdown can take about 20 s
            except Unreachable as e:
                log(f"could not log out: agent-wow is not reachable ({e})")
                return False
            except RpcError as e:
                if time.monotonic() + LOGOUT_RETRY_SECONDS > deadline:
                    log(f"could not log out ({refusal_reason(e)}); the character is still in the world")
                    return False
                log(f"logout refused ({refusal_reason(e)}); retrying in {LOGOUT_RETRY_SECONDS:g}s")
                time.sleep(LOGOUT_RETRY_SECONDS)
                continue
            self.done = "logged out"
            log("logged out")
            return True

    def loop(self) -> None:
        """Observe, ask, act, remember; raises GiveUp when it cannot go on."""
        system, failures = self.system_prompt(), 0
        llm = Llm(self.cfg, {"type": "object", "additionalProperties": False, "required": ["thought", "method", "params"],
                             "properties": {"thought": {"type": "string"}, "method": {"type": "string", "enum": list(self.actions)},
                                            "params": {"type": "object"}}})
        while not self.done:
            if self.turn >= self.cfg.max_steps:
                raise GiveUp(f"used all {self.cfg.max_steps} turns without finishing the goal")
            self.turn += 1
            turn = self.turn
            b = self.retry(self.observe)
            user = self.prompt(turn, b)
            self.last_detail = ""
            if self.cfg.verbose:
                log(f"\n----- prompt -----\n{user}\n------------------")
            try:
                raw = llm.complete(system, user)
            except (HttpError, Unreachable) as e:
                failures += 1
                log(f"[{turn}] model call failed: {e}")
                if failures >= 5:
                    raise GiveUp("the model server failed 5 times in a row") from None
                time.sleep(min(2 * failures, 10))
                continue
            try:
                action, thought, params, raw_params = self.parse(raw, b)
            except ActionError as e:
                failures += 1
                self.last_detail = f"Your last reply was rejected: {e}. Reply with exactly one JSON object as described."
                self.memory.append(f"(turn {turn}) invalid reply: {e}")
                log(f"[{turn}] invalid reply ({e}): {raw[:200]!r}")
                if failures >= 5:
                    raise GiveUp("the model replied with unusable output 5 times in a row") from None
                continue
            failures = 0
            desc = self.describe(action, raw_params, b)
            log(f"[{turn}] {thought or '(no thought given)'}\n      -> {desc}")
            outcome = self.retry(lambda: self.execute(action, params, b))
            log(f"      <- {outcome}")
            self.memory.append(f"(turn {turn}) {desc} -> {outcome}"[:240])
            if self.transcript:
                self.transcript.write(json.dumps({"turn": turn, "time": time.time(), "briefing": b.text, "reply": raw,
                                                  "action": action.name, "params": params, "outcome": outcome,
                                                  "detail": self.last_detail}) + "\n")
                self.transcript.flush()
            if not self.done and self.cfg.pace > 0:
                time.sleep(self.cfg.pace)

    def retry(self, fn):
        """Ride out short agent-wow hiccups; give up if the session is gone."""
        for attempt in range(5):
            try:
                return fn()
            except Unreachable as e:
                log(f"agent-wow unreachable ({e}); retrying")
                time.sleep(2 * (attempt + 1))
        raise GiveUp("agent-wow stopped answering; the session has probably ended")

    def stop(self) -> None:
        if "movement" in self.modules:
            try:
                self.rpc.call("movement.stop", timeout=5)
            except (RpcError, Unreachable):
                pass


def main(argv=None) -> int:
    ap = argparse.ArgumentParser(description="Drive an agent-wow character with a llama.cpp model.")
    ap.add_argument("--goal", default="Travel to Stormwind, then log out")
    ap.add_argument("--llm-url", default="http://localhost:9931/v1/chat/completions")
    ap.add_argument("--rpc-url", default="http://localhost:8086/rpc")
    ap.add_argument("--model", default="gpt-oss-120b-F16", help="model name sent to the server (llama-server ignores it)")
    ap.add_argument("--max-steps", type=int, default=200)
    ap.add_argument("--temperature", type=float, default=0.2)
    ap.add_argument("--max-tokens", type=int, default=256)
    ap.add_argument("--llm-timeout", type=float, default=120)
    ap.add_argument("--no-schema", action="store_true", help="do not constrain replies with a JSON schema")
    ap.add_argument("--radius", type=float, default=40, help="yards to look around")
    ap.add_argument("--nearby", type=int, default=10, help="most units to list")
    ap.add_argument("--memory", type=int, default=8, help="recent actions to remind the model of")
    ap.add_argument("--pace", type=float, default=1.0, help="seconds to pause between turns")
    ap.add_argument("--logout-on-finish", action="store_true", help="log out when the model calls bridge.finish")
    ap.add_argument("--no-logout-on-give-up", dest="logout_on_give_up", action="store_false",
                    help="stay logged in when the bridge gives up (by default it logs out)")
    ap.add_argument("--logout-timeout", type=float, default=120, help="seconds to keep retrying a logout the server refuses")
    ap.add_argument("--log", help="append a JSON line per turn to this file")
    ap.add_argument("--verbose", action="store_true", help="print every prompt")
    cfg = ap.parse_args(argv)
    bridge = Bridge(cfg)
    try:
        return bridge.run()
    except KeyboardInterrupt:
        log("\ninterrupted; stopping the character")
        bridge.stop()
        return 130


if __name__ == "__main__":
    sys.exit(main())
