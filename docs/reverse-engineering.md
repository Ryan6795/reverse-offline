# Reverse-engineering notes

How the protocol and game behaviour were worked out, and the rules for doing more of it safely.

## Rules for the live game
- **Never scan the game's memory in bulk.** Reading all of `/proc/<pid>/mem`, even only the anonymous private
  regions, crashed the game twice (GPU-mapped memory). Only small reads at known addresses are safe, like
  the tracker does.
- **gdb: breakpoints only.** Single-stepping makes the game time out of the match. Use Python breakpoints whose
  `stop()` returns False, and detach by sending gdb SIGTERM. Needs `ptrace_scope=0`.
- **REFramework does not work on Re:Verse** ("Failed to get via.Application"), so there is no Lua scripting.
- **Achievements**: keep the blocker installed and check `rebe_achievements.log` for `hooked ISteamUserStats`.
- Restarting the server drops your match; the game re-queues by itself.
- Wine crash dumps in `<game>/CrashReport/` contain no exception record or context.

## Tools
| Tool | Use |
|---|---|
| `reverse-offline tools tdb [--methods] <type or 0xhash>` | a type's fields (and methods with code addresses from `data/game/tdb_methods_runtime.bin`) from the type database in `Reverse.exe` |
| `reverse-offline tools pak magics` / `pak dump` | list / extract game archive entries by content type |
| `data/game/tdb_type_hashes.json` | every type name ↔ wire hash |
| `internal/netid` | network object ids (`ID(prefix, name)`), body names (`CharOf`) |
| `wire.StreamDecoder` | reference receiver for channel 0x20 (decode `HOST data` / `JOINER data` log lines with it) |
| `objdump -d -M intel --start-address=... Reverse.exe` | static disassembly |

### Type database (TDB v70)
In `Reverse.exe` at file offset 0x6233aa0 (va 0x146234ca0). Relative offsets: types @0x300 (0x50 bytes each,
0x1021b of them; `u32 @+0x18` = the wire hash), methods @0x50ab70, fields @0xc33b50, typeImpl @0xd11d80,
methodImpl @0xda5950, fieldImpl @0xe37d20, strings @0x10fa3a0. Method code addresses exist only in memory
(table @0x14673f810), hence the runtime dump.

`data/game/tdb_type_hashes.json` and `tdb_methods_runtime.bin` are derived from `Reverse.exe` and are not
distributed in this repository; produce them from your own copy of the game.

## Useful addresses (v1.7.0.0)
| What | Address |
|---|---|
| peer dispatcher / ctl handler | 0x142236bd0 / 0x142237e00 |
| channel 0x20 handler | 0x1421b18b0 (message delivery `[r12]->vtable+0xa8` at 0x1421b1fc3 / 0x1421b1ff6) |
| object record dispatcher | 0x1421b7c20 (drops unknown ids) |
| replication base subops | 0x1421cd2e0 |
| wire codec | 0x142257520 |
| account hash (ctl1) | 0x142157750 |
| VillageGameSession.checkPlayerReady / spawnPlayers | 0x1414f6cb0 / 0x141547ee0 |
| Server.handleReadyProgressMessages | 0x1414601f0 |
| SVUserCmd serialize full / delta | 0x1412095b0 / 0x141209ad0 |
| RemoteBOW.createUserCmd / RemoteSurvivor.createUserCmd | 0x140a62e10 / 0x140c3fd70 |
| network object table (tracker; image base 0x140000000, rebased at runtime) | `[[0x147c4ed88]+0x50]+0x180038`, bucket 86, chain +0x20 |
| body transform (tracker) | RGO object +0x10 GameObject, +0x18 Transform, +0x30 position, +0x40 rotation |

## Methods that worked
- **Role swap**: let the bot host and replay a recorded host session, so the real game (as joiner) shows what a
  joiner sends at each step. Then teach those answers to the bots in host mode (`rpc_replies`).
- **Labelled captures**: record your own inputs while doing one action at a time (walk, turn, fire, reload,
  roll) in *Bot hosts* mode; `logs/requests.log` keeps the joiner's packets with decoded lines.
- **Type names**: hashes on the wire are type hashes; look them up in `tdb_type_hashes.json`, then `reverse-offline tools tdb`
  for field order.
- **Collision paths**: resource paths appear as UTF-16 strings in scene files; hash them to find archive entries.

## Open questions
- Creature input: solved (protocol.md, *Creature fields*). Found with the debugger on the host's creature code
  (decoded commands at the deserializer exits, `syncTransform` / `updateServerControl` flags) and by recording the
  game as a joiner turned into a creature: a host-mode session where a bot died, replayed in *Bot hosts* mode
  (`data/recordings/creature/`, local only: the replay, the joiner's decoded commands and `bowdec.py`).
- Crash about 110-116 s after the bots' input streams start (seen four times). The bot timestamps used to start
  at 70 s instead of near 0; changed, effect unconfirmed.
- Props (`SetModel`) collision placement from scene transforms.
- Choosing the map: the host game picks it; no server field controls it.
