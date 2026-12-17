# reverse-offline

An offline server for **Resident Evil Re:Verse** (Steam app 1236300). The official servers are shut down;
reverse-offline answers the game's online services on your own PC and lets you play real matches against
autonomous bots, or with friends over a LAN or VPN.

- Full match flow: sign-in, matchmaking, private lobbies, loading, round timer, respawns.
- Up to 5 bots that join your match as real players. They walk the map using navigation grids built from the
  game's own collision data, aim, shoot, reload, dodge-roll, spread out around you and respawn after death.
- A local control panel for starting the server, choosing the mode and tuning the bots.
- Your choice on Steam achievements: block unlocks while you play offline, or leave them on.
- One-click install on Windows.

## Folder layout

```
reverse-offline/
  reverse-offline, reverse-offline.exe   the program (Linux / Windows)
  Install.bat, Uninstall.bat             one-click setup on Windows
  config/     bot_script.json, players.json, panel_settings.json (written by the panel)
              templates/ (host.json, bot-hosts.json), responses/ (HTTP overrides),
              certs/ (optional, generated locally by scripts/linux/setup_hosts.sh)
  data/       nav/ (navigation grids), game/ (hello ids, learned characters),
              mcol/ + type tables (developer tools only, extracted from your own copy of the game),
              recordings/ (bot-hosts replay, trail.jsonl = where players have stood)
  logs/       disposable, recreated by the server
  scripts/    linux/, windows/, steamblock/ (achievement blocker source + DLL)
  docs/       documentation
  cmd/, internal/, go.mod   source code (Go)
```

## Setup on Windows (one click)

Download **`reverse-offline.exe`** from the Releases page - that one file is everything. Double-click it: the
control panel opens in your browser. In its **Setup** section choose what to do about achievements and press
**Install**. (With the whole project folder, double-clicking `Install.bat` does the same from a console window.)

The exe keeps a copy of itself, its settings and its logs in `%LOCALAPPDATA%\reverse-offline`, so the download can
be deleted afterwards. Setup:

1. finds Re:Verse through Steam (any Steam library; `reverse-offline.exe setup --game "<folder>"` if it isn't found);
2. asks what to do about **Steam achievements** - your choice:
   - **Block**: playing against bots can't unlock achievements on your Steam profile. A wrapper goes in front of the
     game's `steam_api64.dll` (the original is kept as `steam_api64_o.dll`).
   - **Allow**: achievements unlock as usual and the game's files are not touched.
3. creates a **Re-Verse Offline** shortcut on the desktop and in the Start menu.

To play, double-click **Re-Verse Offline**: it opens the control panel, starts the server and launches the game
through Steam already pointed at the server. No Steam launch option is needed. Then search for a public match.

- Change the achievements choice later in the panel's **Setup** section (or run `Install.bat` again), with the game closed.
- If you chose Block: Steam's "verify game files" removes the blocker. The panel's Setup section says so; press
  **Apply** to put it back. When it works, `<game folder>\rebe_achievements.log` contains `hooked ISteamUserStats`.
- Starting the game from Steam directly (not the shortcut or the panel's **Play** button) only reaches the server
  if you add the launch option from the manual setup below.
- For friends to join you, Windows Firewall has to allow `reverse-offline.exe` (it asks on the first start).

## Setup by hand (Linux, or Windows without Install.bat)

1. Steam launch option for Re:Verse (friends on your LAN/VPN use your PC's IP instead of `127.0.0.1`):
   ```
   %command% /Rebe/HjmUriStr:http://127.0.0.1:5080
   ```
2. Achievement blocker, once (optional - skip it to keep achievements on):
   - Linux: `scripts/linux/install_steamblock.sh`
   - Windows: `scripts\windows\install_steamblock.bat` (pass the game folder if it isn't in the default Steam library)

   After launching the game, `<game folder>/rebe_achievements.log` must contain `hooked ISteamUserStats`.
   Steam's "verify game files" removes the blocker; reinstall afterwards.
3. Linux only: the bots' position tracker reads the game's memory, which needs `kernel.yama.ptrace_scope=0`.
   `scripts/linux/install_ptrace.sh` sets it permanently. Windows needs nothing.

No certificates, hosts-file changes or root are needed for the game itself.

## Playing

```
./reverse-offline          # Windows: the Re-Verse Offline shortcut, or double-click reverse-offline.exe
```
The control panel opens at <http://127.0.0.1:5090/>. Press **Start**, launch the game and search for a public
match; the bots fill the lobby immediately. On Windows, **Play** does both: starts the server and launches the game.

| Panel section | What it does |
|---|---|
| Server | Play (Windows), start, stop, save & restart; shows server, tracker, game and match state. Restarting kicks you out of a running match (the panel asks first). |
| Setup (Windows) | Where the game is, whether achievements are blocked or allowed (and a switch for it), whether the shortcut exists. |
| Mode | **You host**: your game hosts, 1-5 autonomous bots join. **Bot hosts**: a recorded bot hosts and you join (a replay; the bot doesn't think). |
| Names & characters | Your name, bot names and a character per bot. Bots can play any character you have played once as host. |
| Bot behaviour | Shooting, missed shots, spread, fire rate, burst size and pauses, range, reaction time, speed, distance, dodge rolls, creature control. |
| Recent events | What the bots are doing (joins, spawns, characters learned, errors). |

Bot settings apply when the server (re)starts. The game picks the map at random unless the panel's *Map* setting names one (the first bot then asks your game for it). *Match length* (experimental) ends the round early or holds the clock at the start for a longer one; it needs at least one bot.

Without the panel: `./reverse-offline serve 5080 --bots 3 --players 4`.

### Playing with friends
- Public match: a match starts when `--players` people are queued; bots fill the rest (`--bots`). In the panel:
  *People* is how many real players to wait for (you included) and *Bots* can be none. A match needs at least 2
  players and holds 6.
- Private lobby: create one in the game; others join with its 4-digit keyword.
- The host PC needs TCP 5080 and UDP 5070 reachable (Linux: `sudo ufw allow 5080/tcp && sudo ufw allow 5070/udp`).
- Over the internet, use a VPN such as Tailscale or ZeroTier and give friends the host's VPN IP.

## Download
Grab `reverse-offline` (Linux) or `reverse-offline.exe` (Windows) from the Releases page. The program carries the
files it needs (bot templates, navigation grids) inside it: run on its own, it unpacks them into
`%LOCALAPPDATA%\reverse-offline` (Linux: `~/.local/share/reverse-offline`) and keeps its settings and logs there.
Put next to a project folder's `config/` and `data/` instead, it uses that folder. Or build it yourself:

## Building
Needs Go 1.23+: `scripts/linux/build.sh` (builds both `reverse-offline` and `reverse-offline.exe`) or
`scripts\windows\build.bat`.

## Known limitations
- Bots in creature form (after dying) close in and use the normal attack only; the attack input is new and little tested.
- Furniture and small props are not in the navigation grids; bots learn those spots by bumping into them.
- An intermittent stall at 92% loading with 3 bots; a fix is in, unconfirmed. Restarting the server clears it.
- Bot hosts mode is a replay: that bot doesn't move or fight on its own.
- The Windows build has not been tested on a Windows PC yet.

## Undo everything
- Linux: `scripts/linux/uninstall.sh` (achievement blocker, ptrace setting, firewall rules, optional
  certificate/hosts setup, leftovers in the game folder). Remove the Steam launch option by hand.
- Windows: **Uninstall** in the panel's Setup section, or double-click `Uninstall.bat` (removes the shortcuts and,
  if installed, the achievement blocker; the game's original `steam_api64.dll` comes back). Then delete
  `%LOCALAPPDATA%\reverse-offline` if you used the exe on its own. Remove a launch option you set by hand.

## Documentation
- [docs/architecture.md](docs/architecture.md) - components, processes, files
- [docs/protocol.md](docs/protocol.md) - HTTP services, signaling, wire format, match flow, messages
- [docs/bots.md](docs/bots.md) - how the bots join, think, move, shoot; configuration reference
- [docs/navigation.md](docs/navigation.md) - collision extraction and the walkability grids
- [docs/reverse-engineering.md](docs/reverse-engineering.md) - tools, game addresses, rules for working on the live game
- [docs/troubleshooting.md](docs/troubleshooting.md) - problems, causes, fixes, known issues

## Game files
This repository contains no Capcom game assets. Everything needed to play (navigation grids, templates) is made by
this project. The developer tools that need raw game data (`tools navbuild`, `tools tdb`) read it from your own
installed copy; see [docs/navigation.md](docs/navigation.md).

## License
[MIT](LICENSE).

Resident Evil and Re:Verse are trademarks of Capcom. This is an unofficial fan project, not
affiliated with or endorsed by Capcom.