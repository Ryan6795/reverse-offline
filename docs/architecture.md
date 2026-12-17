# Architecture

One program, `reverse-offline` (Go; one compiled-in library for zstd), in three modes (`tools` = developer tools):

```
reverse-offline            control panel on 127.0.0.1:5090; starts/stops a server process
reverse-offline serve      the server:

 Re:Verse (Proton/Windows)                 reverse-offline serve
 ─────────────────────────                 ─────────────────────
 HTTP  :5080  ───────────────────────────▶ internal/httpapi    HTTP API + notification WebSocket
                                              └─ internal/lobby  accounts, matchmaking, game sessions, bot accounts
 UDP   :5070  ◀──────────────────────────▶ internal/signaling  DTLS-PSK, wire transport, relay between players
                                              └─ internal/bots   a bot per fake account (host mode / bot-hosts replay)
                                                   ├─ internal/brain    behaviour
                                                   ├─ internal/nav      paths / line of sight on the map grids
                                                   └─ internal/usercmd  input encoding
 game memory ──(small reads)──────────────▶ internal/tracker   player positions (Linux /proc, Windows ReadProcessMemory)
```

| Package | Role |
|---|---|
| `cmd/reverse-offline` | entry point: panel or `serve` |
| `internal/httpapi` | the game's HTTP services, `config/responses/<path>` overrides, notification WebSocket, TLS auto-detect (port 443 setup) |
| `internal/lobby` | players (by IP; names from `config/players.json`), tickets, sessions, pushes; `--bots N` fake accounts `bot-1..N` |
| `internal/signaling` | DTLS 1.2 PSK server (AES-GCM / hand-written AES-CCM-8), the game's reliable transport and conversation, relay |
| `internal/bots` | peer handshake, index stream, host-mode bots (`hostbot.go`), bot-hosts replay (`replay.go`), character loadouts |
| `internal/brain` | positioning, spreading out, line of sight, bursts, dodges |
| `internal/nav` | walkability grids: A*, string pulling, line of sight, reachable spots |
| `internal/usercmd` | survivor and creature input windows |
| `internal/wire` | codec (LZ + rANS), packets, reliable stream decoder, ack-only joiner |
| `internal/netid`, `peerhash`, `msgpack` | network object ids, account hash, msgpack subset |
| `internal/tracker` | reads every player body's position from the game, rebased to the module's load address |
| `internal/panel` | control panel (embedded `page.html`), writes `config/players.json` / `config/bot_script.json`, supervises `serve` |
| `internal/setup` | one-click setup on Windows: find the game, optional achievement blocker, shortcuts, launch the game |
| `internal/logx` | log lines to stdout and `logs/requests.log` |
| `internal/paths` | the folder layout (config/, data/, logs/) |
| `internal/devtools` | developer tools (`reverse-offline tools ...`): archive reader, collision paths, grid builder, type database |

## Threads and timing
The signaling server runs on one goroutine: a socket loop with a 4 ms read timeout that also runs each
connection's scheduler (a heap of timed sends). Bot input streams are self-rescheduling 80 Hz callbacks on that
scheduler, so all per-connection state is touched by one goroutine. The lobby has its own lock and a 250 ms matcher
goroutine. The tracker polls at 10 Hz on its own goroutine and publishes snapshots atomically. Startup work
(character-name table, navigation grids and their connectivity) takes about 80 ms.

## Configuration files
| File | Written by | Read by | Purpose |
|---|---|---|---|
| `config/panel_settings.json` | panel | panel | panel state |
| `config/players.json` | panel | lobby | display names (`127.0.0.1` = you, `bot-N` = bots) |
| `config/bot_script.json` | panel | signaling, bots | the active bot script (template + bot behaviour) |
| `config/templates/host.json` | - | panel | template: you host, bots join |
| `config/templates/bot-hosts.json` | - | panel | template: a recorded bot hosts, you join |
| `data/game/loadouts.json` | bots | bots, panel | characters learned from your PlayerJoin |
| `logs/panel_started.json`, `logs/server.pid` | panel | panel | settings and pid of the running server |

## Data
| Path | Contents |
|---|---|
| `data/game/static_hello_ids.json` | the 113 static scene objects a joining bot says hello to |
| `data/recordings/host_timer7_f2722fd2.log` | the host session replayed in *Bot hosts* mode |
| `data/mcol/` | 909 collision meshes extracted from the game archive (not in the repo; `tools pak dump`) |
| `data/nav/` | per-map walkability grids, `index.json`, `mcol_paths.json` |
| `data/game/tdb_type_hashes.json`, `tdb_methods_runtime.bin` | game type names/hashes and method addresses (not in the repo; developer tools only) |

## Logs
| File | Contents |
|---|---|
| `logs/server_stdout.log` | server output: `[lobby]`, `[signaling]`, `[hostbot]`, `[tracker]` lines, bot status every 2 s |
| `logs/requests.log` | every HTTP request and log line (grows; delete freely) |
| `logs/bot_rx.log` | messages each bot received while loading (diagnosing loading stalls) |
| `logs/host_pos.json`, `data/recordings/trail.jsonl` | tracker output (trail = positions at 2 Hz, used to validate grids) |
| `logs/panel.log` | panel output |

## Game-folder files (optional: only when the player chooses to block achievements)
| File | From | Purpose |
|---|---|---|
| `steam_api64.dll` (+ original as `steam_api64_o.dll`) | `reverse-offline setup` (Windows), scripts/linux/install_steamblock.sh | achievement blocker |
| `rebe_mock.ini`, `rebe_achievements.log`, `.rebe-mock-steamblock` | same | blocker toggle, log, marker |

These keep their historic `rebe-mock` names: the DLL reads `rebe_mock.ini` and the uninstallers look for the markers.

## One-click setup (Windows, `internal/setup`)
| Command | What it does |
|---|---|
| `reverse-offline setup [--achievements block\|allow] [--game DIR]` (`Install.bat`) | finds the game (Steam path from the registry, `libraryfolders.vdf`, `appmanifest_1236300.acf`); asks block/allow unless the flag is given; installs, updates or removes the blocker accordingly; creates the `Re-Verse Offline` shortcuts (desktop, Start menu) |
| `reverse-offline play` (the shortcut, the panel's Play button) | panel + server, then `steam.exe -applaunch 1236300 /Rebe/HjmUriStr:http://127.0.0.1:<port>`; if a panel is already open it is asked to do it (`POST /api/play`) |
| `reverse-offline uninstall [--game DIR]` (`Uninstall.bat`) | removes the shortcuts and the blocker |

A release is the executable alone. `assets.go` (module root) embeds the run-time files: `config/templates`,
`config/bot_script.json`, the navigation grids, `static_hello_ids.json`, `loadouts.json` and the bot-hosts recording.
The root folder is the executable's folder or the working directory when it holds `config/templates`; otherwise the
per-user folder (`%LOCALAPPDATA%\reverse-offline`, `~/.local/share/reverse-offline`). Missing embedded files are
written there at start and existing files are never overwritten. In the per-user case setup also copies the
executable there and points the shortcuts at the copy.

The blocker DLL is embedded in the program (`scripts/steamblock/embed.go`). Setup tells the blocker from the game's own
DLL by its reference to `steam_api64_o`, so it copes with Steam restoring the original ("verify game files") and
refuses to touch a `steam_api64_o.dll` it did not create. It never changes the game folder while the game is running.
