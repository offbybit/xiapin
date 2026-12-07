#!/usr/bin/env bash
set -euo pipefail

PURGE=false
if [[ "${1:-}" == "--purge" ]]; then
    PURGE=true
fi

FILES=(
    "${HOME}/.local/bin/ibus-engine-shuangpin"
    "${HOME}/.local/bin/ime-cli"
    "${HOME}/.local/bin/dictbuild"
    "${HOME}/.local/bin/migrate"
    "${HOME}/.local/share/ibus/component/xiapin.xml"
    "${HOME}/.local/share/ibus/component/shuangpingpro.xml"
    "${HOME}/.local/share/ibus/component/shuangpin.xml"
    "${HOME}/.local/share/shuangpin/shuangpin.dict"
)

for f in "${FILES[@]}"; do
    if [[ -e "${f}" || -L "${f}" ]]; then
        rm -f "${f}"
        echo "[uninstall] Removed ${f}"
    fi
done

if [[ "${PURGE}" == "true" ]]; then
    rm -rf "${HOME}/.local/share/shuangpin" "${HOME}/.config/shuangpin"
    echo "[uninstall] Purged user data/config directories for shuangpin."
else
    echo "[uninstall] Preserved userdb/config under ~/.local/share/shuangpin and ~/.config/shuangpin (use --purge to remove)."
fi

echo "[uninstall] All other system/user IM configurations were left untouched."
