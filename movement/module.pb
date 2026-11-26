
æ
	kit.protoagentwow.kit.v1"

JobRequest
id (	Rid"<
WaitRequest
id (	Rid

timeout_ms (R	timeoutMs"®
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
limit (Rlimit"Ò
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
ä
google/protobuf/any.protogoogle.protobuf"6
Any
type_url (	RtypeUrl
value (RvalueBv
com.google.protobufBAnyProtoPZ,google.golang.org/protobuf/types/known/anypb¢GPBªGoogle.Protobuf.WellKnownTypesbproto3
¾
google/protobuf/empty.protogoogle.protobuf"
EmptyB}
com.google.protobufB
EmptyProtoPZ.google.golang.org/protobuf/types/known/emptypbø¢GPBªGoogle.Protobuf.WellKnownTypesbproto3
§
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
result (2.google.protobuf.AnyRresult2€
SessionK

SendPacket%.agentwow.module.v1.SendPacketRequest.google.protobuf.EmptyE
GetClock.google.protobuf.Empty!.agentwow.module.v1.ClockResponsea
InvokeModule'.agentwow.module.v1.InvokeModuleRequest(.agentwow.module.v1.InvokeModuleResponseB5Z3github.com/agent-wow/agent-wow/pkg/modules/v1;modv1bproto3
Ÿ
movement.protoagentwow.movement.v1api/module/v1/session.protogoogle/protobuf/empty.proto	kit.proto"å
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
job (2.agentwow.kit.v1.JobRjob"®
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