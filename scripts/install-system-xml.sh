#!/usr/bin/env bash
set -euo pipefail

TARGET_XML="/usr/share/ibus/component/shuangpingpro.xml"
EXEC_BIN="${HOME}/.local/bin/ibus-engine-shuangpin"
APPLY=false

while [[ $# -gt 0 ]]; do
    case "$1" in
        --apply)
            APPLY=true
            shift
            ;;
        --exec)
            EXEC_BIN="$2"
            shift 2
            ;;
        *)
            echo "Usage: $0 [--exec /path/to/ibus-engine-shuangpin] [--apply]" >&2
            exit 1
            ;;
    esac
done

XML_CONTENT=$(cat <<EOF
<?xml version="1.0" encoding="utf-8"?>
<component>
	<name>org.freedesktop.IBus.ShuangPingPro</name>
	<description>ShuangPingPro - Pure-Go Chinese Shuangpin Input Method</description>
	<exec>${EXEC_BIN} --ibus</exec>
	<version>0.1.0</version>
	<author>ShuangPingPro</author>
	<license>MIT</license>
	<homepage>https://github.com/local/shuangpin</homepage>
	<textdomain>shuangpingpro</textdomain>
	<engines>
		<engine>
			<name>ShuangPingPro</name>
			<language>zh</language>
			<license>MIT</license>
			<author>ShuangPingPro</author>
			<layout>us</layout>
			<longname>ShuangPingPro (双拼Pro)</longname>
			<description>ShuangPingPro - Pure-Go Chinese Shuangpin Input Method</description>
			<rank>99</rank>
			<symbol>Pro</symbol>
			<icon_prop_key>InputMode</icon_prop_key>
		</engine>
	</engines>
</component>
EOF
)

if [[ "${EUID}" -eq 0 ]]; then
    printf '%s\n' "${XML_CONTENT}" > "${TARGET_XML}"
    chmod 0644 "${TARGET_XML}"
    echo "[system-xml] Installed ${TARGET_XML} (existing component files untouched)."
elif [[ "${APPLY}" == "true" ]]; then
    printf '%s\n' "${XML_CONTENT}" | sudo tee "${TARGET_XML}" >/dev/null
    sudo chmod 0644 "${TARGET_XML}"
    echo "[system-xml] Installed ${TARGET_XML} via sudo (existing component files untouched)."
else
    echo "[system-xml] Optional system-wide IBus component install (creates ONLY ${TARGET_XML}):"
    echo "  $0 --apply"
    echo ""
    echo "Or run manually:"
    echo "  sudo tee ${TARGET_XML} >/dev/null <<'EOF'"
    printf '%s\n' "${XML_CONTENT}"
    echo "EOF"
fi
