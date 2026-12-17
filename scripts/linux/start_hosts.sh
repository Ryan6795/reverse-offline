#!/usr/bin/env bash
# start.sh — setup, start the mock server on 443, self-test with real cert verification,
# then (optionally) launch the game.   Usage: bash start.sh [--no-game]
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"   # project folder (scripts live in scripts/linux)

bash "$SCRIPT_DIR/setup_hosts.sh" || exit 1
echo

pkill -f "$ROOT/reverse-offline serve" 2>/dev/null
sleep 0.5

"$ROOT/reverse-offline" serve 443 5080 &
MOCK_PID=$!
sleep 1
if ! kill -0 $MOCK_PID 2>/dev/null; then
    echo "[!] Mock server failed to start (see message above)."; exit 1
fi

echo "[*] Self-test: resolving hjm.rebe.capcom.com via /etc/hosts and verifying TLS against the mock CA..."
if curl -sS --max-time 5 --cacert "$ROOT/config/certs/ca.crt" https://hjm.rebe.capcom.com/selftest >/dev/null; then
    echo "[*] Self-test passed."
else
    echo "[!] Self-test failed — check /etc/hosts and the server output."
fi

if [[ "$1" != "--no-game" ]]; then
    if pgrep -f 'Reverse.exe' >/dev/null; then
        echo "[!] The game is already running. Quit it and start it again so Wine loads the mock CA."
    else
        echo "[*] Launching RE:Verse..."
        steam steam://rungameid/1236300 >/dev/null 2>&1 &
    fi
fi
echo "[*] Logs: tail -f $ROOT/logs/requests.log     (Ctrl+C here stops the server)"
wait $MOCK_PID
