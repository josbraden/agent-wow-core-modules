
Ê
	kit.protoagentwow.kit.v1"

JobRequest
id (	Rid"<
WaitRequest
id (	Rid

timeout_ms (R	timeoutMs"Æ
Job
id (	Rid
kind (	Rkind
state (	Rstate
detail (	Rdetail
error (	Rerror&
started_unix_ms (RstartedUnixMs"
ended_unix_ms (RendedUnixMs8
result (2 .agentwow.kit.v1.Job.ResultEntryRresult9
ResultEntry
key (	Rkey
value (	Rvalue:8";
EventsRequest
since (Rsince
limit (Rlimit"“
Event
seq (Rseq 
time_unix_ms (R
timeUnixMs
type (	Rtype
text (	Rtext4
data (2 .agentwow.kit.v1.Event.DataEntryRdata7
	DataEntry
key (	Rkey
value (	Rvalue:8"n
EventsResponse.
events (2.agentwow.kit.v1.EventRevents
next (Rnext
dropped (Rdropped"1
Point
x (Rx
y (Ry
z (Rzbproto3
‰
google/protobuf/any.protogoogle.protobuf"6
Any
type_url (	RtypeUrl
value (RvalueBv
com.google.protobufBAnyProtoPZ,google.golang.org/protobuf/types/known/anypb¢GPB™Google.Protobuf.WellKnownTypesbproto3
æ
google/protobuf/empty.protogoogle.protobuf"
EmptyB}
com.google.protobufB
EmptyProtoPZ.google.golang.org/protobuf/types/known/emptypb¯¢GPB™Google.Protobuf.WellKnownTypesbproto3
ß
api/module/v1/session.protoagentwow.module.v1google/protobuf/any.protogoogle/protobuf/empty.proto"?
WorldPacket
opcode (Ropcode
payload (Rpayload"E
SendPacketRequest
opcode (Ropcode
payload (Rpayload"5
ClockResponse$
client_time_ms (RclientTimeMs"u
InvokeModuleRequest
module (	Rmodule
method (	Rmethod.
request (2.google.protobuf.AnyRrequest"D
InvokeModuleResponse,
result (2.google.protobuf.AnyRresult2Ä
SessionK

SendPacket%.agentwow.module.v1.SendPacketRequest.google.protobuf.EmptyE
GetClock.google.protobuf.Empty!.agentwow.module.v1.ClockResponsea
InvokeModule'.agentwow.module.v1.InvokeModuleRequest(.agentwow.module.v1.InvokeModuleResponseB5Z3github.com/agent-wow/agent-wow/pkg/modules/v1;modv1bproto3
ü
movement.protoagentwow.movement.v1api/module/v1/session.protogoogle/protobuf/empty.proto	kit.proto"Â
MovementState
guid (Rguid
map (Rmap
x (Rx
y (Ry
z (Rz 
orientation (Rorientation
phase (	Rphase
moving (Rmoving
rooted	 (Rrooted

controlled
 (R
controlled
ready (Rready
	run_speed (RrunSpeed

walk_speed (R	walkSpeed
flags (Rflags
epoch (Repoch
	remaining (R	remaining8
destination (2.agentwow.kit.v1.PointRdestination&
job (2.agentwow.kit.v1.JobRjob"Æ
MoveRequest
x (Rx
y (Ry
z (Rz*
path (2.agentwow.kit.v1.PointRpath
within (Rwithin
walk (Rwalk

timeout_ms (R	timeoutMs"]
FaceRequest,
point (2.agentwow.kit.v1.PointRpoint 
orientation (Rorientation2±
MovementG
GetState.google.protobuf.Empty#.agentwow.movement.v1.MovementStateA
MoveTo!.agentwow.movement.v1.MoveRequest.agentwow.kit.v1.JobN
Face!.agentwow.movement.v1.FaceRequest#.agentwow.movement.v1.MovementStateC
Stop.google.protobuf.Empty#.agentwow.movement.v1.MovementState;
GetJob.agentwow.kit.v1.JobRequest.agentwow.kit.v1.Job:
Wait.agentwow.kit.v1.WaitRequest.agentwow.kit.v1.Job;
Cancel.agentwow.kit.v1.JobRequest.agentwow.kit.v1.JobI
Events.agentwow.kit.v1.EventsRequest.agentwow.kit.v1.EventsResponseC
OnPacket.agentwow.module.v1.WorldPacket.google.protobuf.Empty>
BeforeLogout.google.protobuf.Empty.google.protobuf.Emptybproto3
⁄
world.protoagentwow.world.v1api/module/v1/session.protogoogle/protobuf/empty.proto	kit.proto"v
QuestLogEntry
quest_id (RquestId
complete (Rcomplete
failed (Rfailed
counts (Rcounts"∂
Self
guid (Rguid
name (	Rname
level (Rlevel
race (	Rrace
class (	Rclass
gender (	Rgender
health (Rhealth

max_health (R	maxHealth

power_type	 (	R	powerType
power
 (Rpower
	max_power (RmaxPower
xp (Rxp"
next_level_xp (RnextLevelXp
money (Rmoney
map (Rmap
x (Rx
y (Ry
z (Rz 
orientation (Rorientation
	in_combat (RinCombat
dead (Rdead
ghost (Rghost
target (Rtarget#
talent_points (RtalentPoints8
quests (2 .agentwow.world.v1.QuestLogEntryRquests%
movement_phase (	RmovementPhase
faction (Rfaction"Ä
Entity
guid (Rguid
kind (	Rkind
entry (Rentry
name (	Rname
title (	Rtitle
level (Rlevel
health (Rhealth

max_health (R	maxHealth
x	 (Rx
y
 (Ry
z (Rz 
orientation (Rorientation
distance (Rdistance
reaction (	Rreaction
dead (Rdead
lootable (Rlootable&
tapped_by_other (RtappedByOther

attackable (R
attackable
	in_combat (RinCombat
target (Rtarget!
targeting_me (RtargetingMe
roles (	Rroles#
creature_type (	RcreatureType
rank (	Rrank
object_type (	R
objectType
moving (Rmoving!
combat_reach (RcombatReach
faction (Rfaction
race (	Rrace
class (	Rclass"˚
NearbyRequest
radius (Rradius
kind (	Rkind
name (	Rname
entry (Rentry
alive (Ralive
hostile (Rhostile

attackable (R
attackable
lootable (Rlootable
role	 (	Rrole
limit
 (Rlimit"á
NearbyResponse5
entities (2.agentwow.world.v1.EntityRentities
total (Rtotal
x (Rx
y (Ry
z (Rz"#
ObjectRequest
guid (Rguid"‚
Item
guid (Rguid
entry (Rentry
name (	Rname
quality (	Rquality
count (Rcount
bag (Rbag
slot (Rslot
equipped (Requipped

durability	 (R
durability%
max_durability
 (RmaxDurability

sell_price (R	sellPrice

item_class (R	itemClass%
inventory_type (RinventoryType"ê
	Inventory-
items (2.agentwow.world.v1.ItemRitems

free_slots (R	freeSlots
total_slots (R
totalSlots
money (Rmoney"+
ItemInfoRequest
entries (Rentries"[
ItemInfoResponse-
items (2.agentwow.world.v1.ItemRitems
pending (Rpending2á
World:
GetSelf.google.protobuf.Empty.agentwow.world.v1.SelfM
Nearby .agentwow.world.v1.NearbyRequest!.agentwow.world.v1.NearbyResponseH
	GetObject .agentwow.world.v1.ObjectRequest.agentwow.world.v1.EntityD
GetInventory.google.protobuf.Empty.agentwow.world.v1.InventoryS
ItemInfo".agentwow.world.v1.ItemInfoRequest#.agentwow.world.v1.ItemInfoResponseI
Events.agentwow.kit.v1.EventsRequest.agentwow.kit.v1.EventsResponseC
OnPacket.agentwow.module.v1.WorldPacket.google.protobuf.Emptybproto3