# Bots

In *You host* mode each bot is a fake account (`bot-1`..`bot-3`) that joins your match like a real player.
Your game simulates everything (damage, collision, the round); a bot only sends what a real client sends:
join messages, loading answers, ownership acceptances and an input stream.

## Lifecycle (internal/bots/hostbot.go)

1. **Join**: when the bot's DTLS connection carries the first real data from your game, the bot sends its
   generated join: a hello to each of the 113 static scene objects (`data/game/static_hello_ids.json`), then its
   own `PlayerJoin` with its name, account, slot and character loadout.
2. **Loading**: table-driven replies (`rpc_replies` in the script) answer each `ReadyProgress` phase and
   `DataCheck` with the bot's slot. Every ownership claim from the host is accepted.
3. **Spawn**: after the host confirms the bot's puppet and survivor body, the bot sends the survivor messages
   and `SurvivorReady`, then starts its input stream.
4. **Playing**: an 80 Hz tick reads the tracker's latest positions, asks the brain what to do, builds a
   5-command input window and sends it.
5. **Death and respawn**: when the host claims a new body for the bot, the stream switches to it. Bodies
   alternate survivor → creature → survivor; a new survivor body gets a full magazine.

All bots share one process. Bot state is keyed by (your peer, bot peer).

## Brain (internal/brain)

States: **hold** (stand at a spot, shoot in bursts), **relocate** (walk to a new spot every 2.5-6 s),
**catchup** (you are further than `catchup` m), plus short **strafe**/**roll** dodges.

- **Navigation**: paths come from the map's walkability grid (`internal/nav`): A* over 0.5 m cells, straightened.
  When the game holds the bot back (its commanded position and the position your game resolved drift apart for
  0.4 s), the bot snaps to the real position, blocks that cell for 25 s and re-plans. Maps without a grid fall
  back to a graph of places you have walked.
- **Picking spots**: reachable cells `near`..`far` m from you with line of sight to you, scored so that each
  bot keeps its own side of you (120° apart), stays `spacing` m away from other bots and their destinations,
  and doesn't cross the map. With `roam_chance` a bot instead wanders 18-35 m away for 12-25 s.
- **Shooting**: only with line of sight on the grid, within `shoot_range`, after a `reaction` delay and outside
  a 5 s grace period after you respawn. With `move_shoot` (default) a bot keeps walking its path while the gun is
  up, at `aim_speed` instead of `speed`, and runs again when it lowers the gun between bursts; it never shoots
  during a dodge (roll or strafe). Without `move_shoot` it stands still to shoot. One aim offset per burst (`miss_chance` of
  them clear misses 1.2-2.2 m beside you, otherwise within `spread`), eased toward at `aim_track` and led `lead` s
  ahead of where you are moving. After losing sight of you a bot stays alert for `memory` s, so peeking back out
  draws fire at once. Bursts of
  `burst` shots at `fire_rate`, then `burst_pause`. The gun is lowered between bursts.
- **Reload**: handled in hostbot exactly like a real client (see protocol.md); the brain doesn't fire while
  reloading.
- **Dodging**: when you aim at a bot (your facing within `aim_cone_deg`), it rolls (`roll_chance`) or strafes
  sideways onto walkable floor, at most every `dodge_cooldown` s.
- **Height**: from the position your game resolved, otherwise from the grid's floor.

## Characters
`PlayerJoin` carries the character (`StartUpType`) and character-specific costume/weapon fields. The bots only
use loadouts seen in a real PlayerJoin. Your game sends yours to every bot, so each character you play as host
is learned into `data/game/loadouts.json` (the panel's events show `learned loadout for ...`). Bots are given
different learned characters; the panel can pin one per bot (`bot_characters` in the script).

## Configuration reference

`config/bot_script.json` is written by the panel from a template. Keys under `usercmd_synth`:

| Key | Default | Meaning |
|---|---|---|
| `mode` | roam | brain mode |
| `hz` | 80 | input rate |
| `shoot` | true | bots shoot |
| `move_shoot` | true | shoot while walking a path (off: stand still to shoot) |
| `aim_speed` | 1.8 | walk speed with the gun up, m/s |
| `hold_walk_bits` | 320 (0x0140) | `petientBits` sent while walking with the gun up (protocol.md); 272 (0x0110) is the standing-aim value |
| `creature` | true | control the creature body after death |
| `creature_attack_bits` | 4 | creature attack input (4 = normal attack, 0 = never attack, keep shooting distance) |
| `creature_attack_range` | 1.9 | m: press the attack when you are this close to where your game has the creature |
| `creature_speed` | 3 | m/s of the creature's walk loop (its start phase covers 1.4 m/s); it re-plans to your position 3 times a second |
| `creature_follow` | 4.5 | m: between attacks the creature trails you at this distance |
| `creature_attack_pause` | [3.5, 6] | s between attacks; when it is over the creature closes in for one hit, then drops back |
| `fire_rate` | 8 | shots per second within a burst |
| `burst` | [5, 10] | shots per burst (min, max) |
| `burst_pause` | [0.4, 1.0] | seconds between bursts |
| `miss_chance` | 0.05 | fraction of bursts aimed as clear misses |
| `spread` | 0.25 | m, aim offset of other bursts |
| `shoot_range` | 28 | m |
| `reaction` | [0.3, 0.7] | s before opening fire after seeing you |
| `memory` | 2 | s a bot stays alert after losing sight of you: if you reappear within this it fires without a new reaction delay |
| `lead` | 0.2 | s of your movement the bot aims ahead of you |
| `aim_track` | 14 | how fast the aim follows its target, 1/s (higher snaps faster) |
| `speed` | 3.9 | run speed, m/s |
| `near`, `far` | 7, 14 | preferred distance from you, m |
| `catchup` | 24 | m; further than this the bot runs back toward you |
| `warp` | 150 | m; further than this the bot is placed near you |
| `spacing` | 9 | m between bots |
| `roam_chance` | 0.3 | chance a relocation is a wander away from you |
| `roll_chance` | 0.7 | roll instead of strafe when dodging |
| `dodge_cooldown` | 1.8 | s |
| `aim_cone_deg` | 12 | your facing within this of a bot counts as aiming at it |
| `turn_rate` | 7 | rad/s body turn speed |

Other script keys: `organic_join` (generated join), `rpc_replies` / `survivor_ready` (templated replies;
`{slot}`, `{puppet}`, `{A}`, `{B}` are filled per bot), `index_replies`, `accept_ownership`, `ack_only_data`,
`player_join_account`, `bot_characters`, `joiner_replay` (fallback recorded join).

## Bot hosts mode
`config/templates/bot-hosts.json` replays a recorded host session (`data/recordings/host_timer7_f2722fd2.log`) with
event gates: recorded host packets after `PlayerReady`, `SurvivorReady` and each `RPCGameModeSysn` are held
until your game sends the same message. You get a full match with timer, but the hosting bot is a recording.

## Status lines
Every 2 s per bot in `logs/server_stdout.log`:
```
[hostbot] bot 2 cmd=(x,y,z) host=(x,y,z) d_xz=0.32 dy=0.00 state=hold ammo=34 shots=16 reload=n los=y
```
`cmd` is where the bot wants to be, `host` where your game has it. A large `d_xz` means it is blocked.
