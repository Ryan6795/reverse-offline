# Protocol

Everything here was reverse engineered from `Reverse.exe` (v1.7.0.0) and live traffic. Addresses are
virtual addresses in that build.

## 1. HTTP services (internal/httpapi)

The launch option `/Rebe/HjmUriStr:http://<host>:5080` replaces the service root, so the game talks plain HTTP
to the server. The server builds every URL it returns from the address the game used.

| Order | Request | Notes |
|---|---|---|
| 1 | `GET /systems/RVS-B-WW/40000/system.json` | needs `json_ver` "1.0.2", `working_state` "alive", int `api_timeout`, string keys `mtm mtms tmr nkm wlt selector` |
| 2 | `POST /v1/steam-steam/sign/RVS-B-WW` | Steam ticket → `rebe_token` (JWT with `iat`, `exp`, `linked`), `gcp_token`, `gcp_token_expire`; must be 200 |
| 3 | `GET /v1/selector/destination?revision=40000` | service endpoints and timeouts; the `notification` endpoint must be a `ws://` URL |
| 4 | `POST /v1/open/RVS-B-WW` | `session_key`, `expires_at` |
| 5 | `POST /v1/verify/RVS-B-WW` | `id_token.{sub, sub_nickname}` |
| then | matchmaking, gameSession, signaling endpoints | implemented in internal/lobby |

Push notifications use the WebSocket: the client sends `{"command": "session_assign" | "session_refresh" |
"retransmission", ...}`; the server acknowledges with `{"dataFormatType": "CMD_RESPONSE", "command": ...}` and
pushes `{"dataFormatType": "MSG_DATA", "seq", "dataType", "data": {"data": ...}}`.

Matchmaking: the game posts a ticket (`rulesetName` match_master, MMR attribute); there is no map field. The
host picks the stage and announces it with `RPCReadyToStartGameMsg` (2f33dcc5, `playGroundID` = `LobbyUI.StageID`:
1 RPD, 2 BH, 3 Village, 4 Tutorial, 5 Playground, 6 Test). It obeys an `RPCPlayGroundMsg` (3ca5c326: PlayGroundID,
PrivateMatchReadyBits) sent to it by a joiner right after that joiner's PlayerJoin: script key `stage`, the
panel's *Map* setting (seen working for Village; 4 and 5 untested). When
enough players are queued the lobby creates a game session and pushes the offer; players join and PATCH their
signaling, then connect to UDP 5070.

## 2. Signaling (UDP 5070)

DTLS 1.2 with PSK (GCM and CCM8 suites), implemented in internal/signaling. Every game keeps exactly one UDP
socket, so all peer traffic is relayed by the server; there is no direct P2P.

Inside DTLS, the wire codec (`internal/wire`, game function 0x142257520) frames packets. A channel byte with
`0x80` set means packet-level compression: an LZ mode, and an rANS mode (11-bit/2048-slot table stored as an
Elias-gamma run list at the end, 24-bit initial state).

### Peer control
- `01 02 01 <u64>` ctl1: the receiver's account hash (`internal/peerhash`, a 63-bit CRC of the 37-byte zero-padded
  account id, game function 0x142157750). A wrong hash marks the peer failed (error 0x1a).
- `01 02 02 <0x60> <u32 token>` ctl2: each side's session token. `01 02 03` / `04` ctl3/4: flags.
- Streams `02 01` (ctrl) and `03 01` (index): `<sender token><dest token><u16 ack>` then records
  `(u16 seq, u16 len, data)`. Ctrl record `01` = ready. Index op `01 01` from a joiner makes the host answer
  `01 02 <slot>`, the joiner's slot.
- Data `04 02 <tokens> <u16 len> <payload>`: channel 0x20 carries the game messages.

### Channel 0x20
Header: `seq32 | b4 | rel | ack (0xff none) | b7`, then messages: `flags, len, data`.

| Flag bits | Meaning |
|---|---|
| `& 3` | reliability (0 unreliable, 1/2 reliable, 3 control); reliable messages are numbered by `rel`, consecutive within a packet |
| `& 4` | length + 256 |
| `& 8` | more fragments follow; the receiver reassembles, then decompresses once |
| `& 0x10` | per-direction stateful LZ compression (state must stay in sync, duplicates must be dropped, gaps held) |

`wire.StreamDecoder` is the reference receiver. It drops duplicates, holds reliable messages that arrive
ahead of a gap until the gap is filled, still scans late packets for reliable messages, reassembles fragments,
and keeps the LZ state in sync.

## 3. Messages

Messages are msgpack. Routed messages start with a header array `[0 (routed), bin destSlotMask, msgId,
serial or joiner slot, 0, {...}]`; object messages start with a network object id.

### Network object ids
`id = MurmurHash3_x86_32(UTF-16LE(prefix + name), seed 0xffffffff)` (`internal/netid`). Prefixes: `RPC` managers and
RPC targets, `RPF` RemoteSlots (via.puppet RemotePrefab), `RGO` scene/game objects, also `RPA RPB RPQ RBF MPNP`.
Player bodies are `obj_RemoteSlot_<slot><life>_<n>`: slot 00 is the host, `<life>` counts lives (01 first life),
and `<n>` is a per-process spawn counter. A bot's bodies alternate survivor → creature → survivor.

Message types and method ids are the RE Engine type hash (`fqn_hash`) from the type database
(`data/game/tdb_type_hashes.json`; `reverse-offline tools tdb <name>` prints fields).

### Ownership
Object records are `[objId, subop, ...]`. Base subops 0-5 (handler 0x1421cd2e0): the joiner requests with
`0 [10, 0xff, -1]`, the host claims with `[id, 2, 0, 0, 0, epoch]`, the joiner accepts with routed 0x204
`[id, 3, 10, 0xff, 0, epoch]`, the host confirms `[id, 4, 0, epoch]`. RemotePrefab class subops start at 10
(11 = instantiate). Unknown object ids are silently dropped by the receiver.

### Join and loading (you host)
1. Index op1 → host assigns a slot.
2. Join message `0x8e4edd27` with routed header `[0, mask, 0x204, <joiner slot>, 0, {0: host token}]`.
3. Hellos to the 113 static objects (routed 0x324 `[id, 0, 10, 0xff, -1, 0]`).
4. `VillageGameSession.PlayerJoin` (0xe3bac056) to GameFlowManager (0xf7a30be3). The last argument
   (GameDataMsg.memberIndex) must be the joiner's slot; `Server.handleJoinMessages` files the join under it.
5. Loading phases: `ReadyProgress` (0xdf018130) `(state, slot)`. ReadyState: TimeOut -1, MapReady 1,
   DataReady 2, PlayerReady 3, SurvivorReady 4. The host broadcasts a phase; each joiner answers with its slot.
   `DataCheck` (0x391c5c75) triggers the DataReady answer.
6. Host claims the bot's puppet and bodies; the bot accepts. After its survivor is confirmed the bot sends the
   survivor messages and `SurvivorReady (4, slot)`.
7. `RPCGameModeSysn(slot)` (System 6e518f98 . e0c614c0) must be sent twice: at ready and again after the
   host's `RPCGameModeEndCountDown` (48c145a4). Then the host sends `SwitchTimerMsg` (4c90fa8a) and the round
   timer runs.

### PlayerJoin fields
`machineType, servicePlatformType, masterName, platformName, masterUniqueId (bin45 with the 37-byte account),
StartUpType, survivorCostume, victoryMotion, bowCostume[6], weaponCostume[2], weaponType[2],
specialWeaponGunBuddyID, basicWeaponGunBuddyID, MatchmakingRating, CharacterUsedTime, TotalUsedTime, memberIndex`.

`StartUpType` (CharacterDefine.CharacterType): 1 Leon, 2 Claire, 3 Hunk, 4 Jill, 5 Carlos (in the enum only, not selectable), 6 Ada, 7 Chris,
8 Umber Eyes, 9 Canine, 10 Lobo, 11 Night Howl, 12 Tundra (then the creatures: SuperTyrant, Hunter, FatMolded,
JackBaker, Nemesis, Lycan).

Which of them can be picked depends on the title update the server reports: `TUVer` in `custom_property` of
`system.json`, a name from `app.village.ExtraContents.PatchType` (PREMASTER, MAIN_GAME, TITLE_UPDATE_1_0, 1_A, 1_B,
2_3, 2_A, 2_B, 3_5, 3_A, 3_B, 3_C, 4_9, 4_A, 4_B). The game keeps it as `ExtraContentsManager.CurrentPatchType`
and each character has the patch that released it (`CharacterSpawnData.PatchType`). Not sending it leaves the
launch roster (through Chris). A value newer than the game's content makes it say a newer version is available and
disconnect: on Steam build 11027038 that happens from TITLE_UPDATE_3_B up, while TITLE_UPDATE_3_5 is accepted and
has every survivor (Canine is still missing on 2_B). It is the panel's *Game content* setting
(`serve --tu <name>`, default TITLE_UPDATE_3_5, `--tu none` sends nothing). The other keys
`app.village.network.CustomPropertyParser` knows: `maintenance.end_time`, `Version`, `EulaVer`, `OBT`, `D2Deadline`,
`ELOFormulaConstant`, `MR_Factor`, `LoserValues` (`MR_Under`, `LoserValue`), `LoserValue_NewCharacter`, `Weapons`,
`Skills` (`k`, `v`).
`weaponType` depends on the character (Claire: `[512, 24576]`); the bots copy whole loadouts they have seen.

## 4. Player input: RemotePlayer.UserCmdMsg (0x254230c3)

Sent to `RPC + <body name>`, flags 0x20 (unreliable), ~80 Hz. Arguments: `[baseTimestamp 0, bin bits, bin bytes]`.
A message carries the last 5 commands: the first in full, the rest as deltas against the previous one.
Timestamps are milliseconds since the sender's stream started.

Encoding (`internal/usercmd`, from SimpleBitStream / SVUserCmd.serialize 0x1412095b0 / 0x141209ad0):
- `bits` is a BitArray, LSB-first per byte.
- Per-byte compare: equal byte → bit 1; different → bit 0 plus the byte.
- Position delta: one flag byte `cx*36 + cy*6 + cz`, per axis class 0 none, 2/3 one byte `|d|*2048` (±),
  4/5 uint16, 1 full float.
- Angles are radians × 2048; engine forward = `(sin yaw, cos yaw)`.

### Survivor fields (SVUserCmd)
| Field | Values |
|---|---|
| `st86` = `petientBits` (held orders) | 0x0001 idle, 0x0008 moving, 0x0110 aiming, 0x0120 frame a shot fires; 0x0140 walking while aiming (inferred, see below) |
| `st88` = `precedeBits` (one-off orders) | 0x0004 trigger held, 0x0008 reloading (~0.4 s), 0x0800 roll (~0.2 s), 0x0001 sprint |
| `seq8a` = `precedeID` | action counter: +1 per shot, roll start/end, reload end |
| aim (A, B) | A = point the camera ray hits; B = ray start at the gun (pos + 0.5 m forward, ~0.3 m to the side, +1.35 m up) |
| `v90` | top byte = rounds in the magazine (50), low bytes 0x000223 |
| `v94` | `spread << 16 | low`. Spread 8000 idle, eases to 10000 while aiming, -150 per shot, floor 6500. Low: on a shot frame `shot# << 12 | 0x200 | r`, afterwards `r` (0x200 = a round was fired) |

The game's names (type database, `app.village.network.UserCmd` / `SVUserCmd`), in wire order: timestamp, position,
rotationY, movePower, watchDirTarget, moveAngleTarget, wheelRateTarget, faceDirTarget, bWarp, bHold (an aim ray
follows), bWeaponCritical, petientBits, precedeBits, precedeID, skillBits, camShieldPoint + camRayStartPoint (aim A,
B), weaponSync (`v90`), shellSync, shellSpread (`v94`).

Both bit fields are sets of orders: bit `value - 1` of the enums in `app.village.SurvivorDefine.ActionOrder`.

| Bit | `Petient` | `Precede` |
|---|---|---|
| 0x0001 | IDLE | TURN |
| 0x0002 | LIGHT_WHEEL | QUICK_TURN |
| 0x0004 | MOVE | ATTACK |
| 0x0008 | JOG | RELOAD |
| 0x0010 | HOLD | CHANGE_WEAPON |
| 0x0020 | HOLD_WHEEL | SWITCH_SIGHT |
| 0x0040 | HOLD_WALK | SWITCH_LIGHT |
| 0x0080 | EX_HOLD_WALK | CHANGE_BULLET |
| 0x0100 | FOCUS_HOLD | STEP_UP |
| 0x0200 | HOLD_DODGE | STEP_DOWN |
| 0x0400 | FALL | FORCE_EQUIP_KNIFE |
| 0x0800 | SKILL_CANCEL | HOLD_DODGE |
| 0x1000.. | SKILL01_FULLBODY, SKILL02_FULLBODY, SKILL01_UPPERBODY, SKILL02_UPPERBODY | the same four |

This matches every captured value: aiming = HOLD + FOCUS_HOLD, the shot frame = HOLD_WHEEL + FOCUS_HOLD, moving =
JOG, trigger = ATTACK, reload = RELOAD, roll = HOLD_DODGE. Walking while aiming has not been captured from a real
client: the bots send HOLD_WALK + FOCUS_HOLD (0x0140), by analogy with the two captured aim values, with
moveAngleTarget = the direction of travel and rotationY = the facing. `hold_walk_bits` in the script overrides it.

Reload: when the magazine reaches 0 the client sets the reload flag for ~0.4 s and lowers the gun; the
magazine shows 50 again ~1.35 s after the reload started. The host does not accept a magazine refill without it.
Invalid action states (e.g. st86 0x0100 or 0x0800) crash the host.

### Creature fields (BOWUserCmd)
Base UserCmd: timestamp, position, rotationY, movePower, watchDirTarget, moveAngleTarget, wheelRateTarget,
bWarp, camShieldPoint, camRayStartPoint, shellSync. BOWUserCmd adds actionBits (u16), shellSpread, fireSlur,
bIsLookAtActive, bIsInhibitPlayerControl, moveSpeedRate. Wire order (BOWUserCmd.deserialize 0x14127a740 full /
0x14127ab60 delta): rotationY, movePower, wheelRateTarget, moveAngleTarget, watchDirTarget, bWarp,
bIsLookAtActive, bIsInhibitPlayerControl, actionBits, [aim], shellSync, shellSpread, fireSlur, moveSpeedRate.
The floats go through one decoder (0x1411af260 full, 0x1411af390 delta) with a mode per field:

| field | full | delta |
|---|---|---|
| rotationY (radians) | i16 of value*2048 | size class + bytes (as survivor floats) |
| movePower, wheelRateTarget, moveSpeedRate | i16 of value*2048 | that i16 byte-masked against the previous one |
| moveAngleTarget, watchDirTarget (degrees, absolute: atan2(dx, dz)) | u16 of (deg+180)*100 | that u16 byte-masked against the previous one, rebuilt by the game from its float (can be one lower) |
| fireSlur | i32 of value*2048 byte-masked against 0 | size class + bytes |

actionBits, as `PlayerBOWControllerThink.isExecuteActionType` (0x140f31c70) tests them: WALK 0x1, WHEEL 0x2,
NORMAL_ATTACK 0x4, HEAVY_ATTACK 0x8, SPECIAL_SKILL 0x10, ULTIMATE_SKILL 0x20, TURN 0x40, WATCH_TURN 0x80 (IDLE has
no bit). Every creature's control table (`BOWPlayerControlActionTable`, a user file in the archive) maps R2 to
NORMAL_ATTACK, R1 to SPECIAL_SKILL and L1 to ULTIMATE_SKILL. A real client (recorded as a joiner) also reports its
movement phase in the high bits: 0x8200 start (~0.8 s, the creature turns into the direction and covers ~1.3 m/s),
0x8400 walk loop (~3 m/s), 0x8800 stop (walk released, movePower easing to 0 over ~1.5 s while the stop motion
carries the body ~1.3 m), then 0. While the facing (rotationY) lags the move direction it adds WHEEL with
wheelRateTarget +-1, and watchDirTarget equals moveAngleTarget while walking. While WALK is held the host moves the
body to the command positions (`updateServerControl` sets ForceSyncPosition); without the phase bits it never
runs the walk cycle and the body glides in a frozen pose. A client sends nothing else for its creature: no
ActionSync answers and no object records (the host owns and simulates the body). The host never builds commands for its own character (`updateControlHost` is empty).
