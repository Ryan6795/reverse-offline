#!/usr/bin/env bash
# install_ptrace.sh - let the position tracker read the game's memory permanently (Linux).
# Sets kernel.yama.ptrace_scope=0 now and at every boot via /etc/sysctl.d. Undo: uninstall.sh.
CONF=/etc/sysctl.d/60-reverse-offline-ptrace.conf
printf '# reverse-offline: allow the position tracker to read Re:Verse memory (undo: scripts/linux/uninstall.sh)\nkernel.yama.ptrace_scope = 0\n' | sudo tee "$CONF" >/dev/null || exit 1
sudo sysctl -q -p "$CONF" && echo "ptrace_scope = $(cat /proc/sys/kernel/yama/ptrace_scope) (permanent via $CONF)"
