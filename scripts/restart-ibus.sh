#!/usr/bin/env bash
set -euo pipefail

export IBUS_COMPONENT_PATH="${HOME}/.local/share/ibus/component:/usr/share/ibus/component"

if [[ -n "${DISPLAY:-}" || -n "${WAYLAND_DISPLAY:-}" ]]; then
    if command -v ibus-daemon >/dev/null 2>&1; then
        echo "[ibus] Restarting ibus-daemon with IBUS_COMPONENT_PATH=${IBUS_COMPONENT_PATH}"
        ibus-daemon -drx
    else
        echo "[ibus] Error: ibus-daemon not found in PATH" >&2
        exit 1
    fi
else
    echo "[ibus] No DISPLAY or WAYLAND_DISPLAY detected in current shell."
    echo "[ibus] Run the following inside your desktop session to restart IBus with ShuangPingPro:"
    echo "  IBUS_COMPONENT_PATH=\"${IBUS_COMPONENT_PATH}\" ibus-daemon -drx"
fi

cat <<'EOF'

========================================================================
1. Zero-touch per-app verification (no system IM session changes):
   IBUS_COMPONENT_PATH="$HOME/.local/share/ibus/component:/usr/share/ibus/component" ibus-daemon -drx
   ibus engine ShuangPingPro
   GTK_IM_MODULE=ibus QT_IM_MODULE=ibus XMODIFIERS=@im=ibus <your-app>

   (For example: GTK_IM_MODULE=ibus QT_IM_MODULE=ibus XMODIFIERS=@im=ibus gedit)

2. Optional opt-in desktop session switch & rollback:
   # Switch desktop session to IBus (takes effect after re-login):
   im-config -n ibus

   # Roll back to previous / default desktop IM at any time:
   im-config -n default    # or: im-config -n fcitx
========================================================================
EOF
