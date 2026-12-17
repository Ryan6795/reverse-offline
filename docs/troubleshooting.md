# Troubleshooting

## Quick checks
- Server running and its match port open: the panel's Server dot, or `grep -c ':13CE ' /proc/net/udp`
  (prints 1 when UDP 5070 is bound).
- Bots positioned: `tail -f logs/server_stdout.log | grep hostbot`.
- Tracker following the game: `[tracker]` lines in `logs/server_stdout.log`, `logs/host_pos.json` updating.

## Problems

| Symptom | Cause | Fix |
|---|---|---|
| Stuck on "searching for opponents" | two server copies started at once (one holds TCP 5080, the other UDP 5070), or the server isn't running | Stop and start once from the panel (it now refuses parallel starts and waits for the ports) |
| Stuck at "waiting for players to join" | the game registered fewer bots than expected (intermittent) | Restart the server from the panel; the game re-queues |
| Stuck at 92% loading | a bot missed a message and the host waits for its answer. A decoder fix (reordered packets) is in; unconfirmed | Restart the server. If it repeats, keep `logs/bot_rx.log` and `logs/server_stdout.log` for comparison |
| Can't leave a loading screen | the game waits for the server | Restart the server; the game drops back to the menu |
| Bots stand still / appear in the sky at start | the tracker can't read the game's memory | Linux: run `scripts/linux/install_ptrace.sh` (permanent); check `[tracker]` lines in the log |
| Bots don't shoot | no line of sight, `shoot` off, or still reacting | Check `los=` and `ammo=` in the status lines |
| Bots run out of ammo | old builds refilled the magazine without a reload | Current build reloads like a real client |
| Bots never hit | old builds started the shot ray behind the bot | Fixed (ray starts at the gun) |
| All bots are Claire | bots only know characters you have played as host | Play one match as another character; the panel shows `learned loadout for ...` |
| Respawned bots spin and can't shoot | old builds treated the respawned survivor as a creature | Fixed (bodies alternate survivor/creature) |
| Creature-form bots don't attack | new, little tested: `actionBits` 0x4 (normal attack) within `creature_attack_range` | Check for `creature attack` lines in the log; `"creature_attack_bits": 0` in the script switches it off |
| Bots bunch up in corridors | few valid spots on narrow maps | Raise `spacing` / lower `near` in the panel |
| Game crashes ~2 minutes into a match | under investigation (see reverse-engineering.md) | Note the time since the match started and report it |
| Game crashed when something read its memory | bulk memory scanning | Never scan the game's memory (only the tracker's small reads) |
| Achievements unlock although you chose to block them | blocker missing after a Steam file verification | Windows: panel > Setup > Apply (or `Install.bat`). Linux: rerun `scripts/linux/install_steamblock.sh`. Check `rebe_achievements.log` |
| Install.bat: "Re:Verse is not installed in any Steam library" | the game is somewhere Steam doesn't list | `Install.bat --game "<game folder>"` |
| Install.bat / panel Setup: "Re:Verse is running" | the game's files can't be changed while it runs | Close the game, run it again |
| The shortcut opens the panel but the game doesn't start | Steam not running/installed, or it is asking to confirm the launch | Look for a Steam window; otherwise set the launch option by hand (README) and start the game from Steam |

## Logs worth keeping when something breaks
- `logs/server_stdout.log` (cleared on each server start)
- `logs/bot_rx.log` (loading-phase messages per bot)
- `logs/requests.log` (large; every request and packet)
- `<game>/CrashReport/<time>/` (only the time is useful)

## Known issues and next steps
- Creature-form bots: confirm the attack bit in game; special skill (0x10) and ultimate (0x20) are not used yet.
- Props collision in the navigation grids.
- Bot hosts mode is a replay; autonomous bot hosting is not built.
- Map selection is not possible from the server.
