#!/usr/bin/env bash
# install_steamblock.sh — block Steam achievement unlocks from Resident Evil Re:Verse.
# Puts a wrapper steam_api64.dll (built from scripts/steamblock/steamblock.c) in front of the game's original,
# which is kept as steam_api64_o.dll. Toggle in <game>/rebe_mock.ini:  [steam] block_achievements=1|0
# Blocked calls are logged to <game>/rebe_achievements.log. Undo with uninstall.sh.
# NOTE: Steam "Verify integrity of game files" restores the original DLL = blocker silently gone; rerun this.
set -e
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"   # project folder (scripts live in scripts/linux)
GAME="$HOME/.local/share/Steam/steamapps/common/Resident Evil ReVerse"
WRAP="$ROOT/scripts/steamblock/steam_api64.dll"
[ -f "$WRAP" ] || { echo "build scripts/steamblock/steam_api64.dll first"; exit 1; }
if [ -e "$GAME/.rebe-mock-steamblock" ]; then
    cp "$WRAP" "$GAME/steam_api64.dll"; echo "steamblock updated"; 
else
    [ -e "$GAME/steam_api64_o.dll" ] && { echo "steam_api64_o.dll already exists (not ours) — refusing"; exit 1; }
    mv "$GAME/steam_api64.dll" "$GAME/steam_api64_o.dll"
    cp "$WRAP" "$GAME/steam_api64.dll"
    touch "$GAME/.rebe-mock-steamblock"
    echo "steamblock installed (original kept as steam_api64_o.dll)"
fi
[ -e "$GAME/rebe_mock.ini" ] || printf '[steam]\r\n; 1 = block Steam achievement unlocks (default), 0 = allow\r\nblock_achievements=1\r\n' > "$GAME/rebe_mock.ini"
grep -i block_achievements "$GAME/rebe_mock.ini"
