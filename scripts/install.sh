#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"

BIN_DIR="${HOME}/.local/bin"
DATA_DIR="${HOME}/.local/share/shuangpin"
IBUS_COMP_DIR="${HOME}/.local/share/ibus/component"
EXEC_BIN="${BIN_DIR}/ibus-engine-shuangpin"
XML_FILE="${IBUS_COMP_DIR}/xiapin.xml"

mkdir -p "${BIN_DIR}" "${DATA_DIR}" "${IBUS_COMP_DIR}"

if [[ ! -x "${ROOT_DIR}/bin/ibus-engine-shuangpin" ]]; then
    echo "[install] Building binaries with GOPROXY=off..."
    (cd "${ROOT_DIR}" && GOPROXY=off make build)
fi

for name in ibus-engine-shuangpin ime-cli dictbuild migrate; do
    if [[ -x "${ROOT_DIR}/bin/${name}" ]]; then
        install -m 0755 "${ROOT_DIR}/bin/${name}" "${BIN_DIR}/${name}"
        echo "[install] Installed ${BIN_DIR}/${name}"
    fi
done

if [[ -f "${ROOT_DIR}/data/shuangpin.dict" ]]; then
    install -m 0644 "${ROOT_DIR}/data/shuangpin.dict" "${DATA_DIR}/shuangpin.dict"
    echo "[install] Installed ${DATA_DIR}/shuangpin.dict"
else
    echo "[install] Note: ${ROOT_DIR}/data/shuangpin.dict not found yet; run 'make dict' and re-run install."
fi

for legacy in "${IBUS_COMP_DIR}/shuangpin.xml" "${IBUS_COMP_DIR}/shuangpingpro.xml"; do
    if [[ -f "${legacy}" ]] && grep -qE "org\.freedesktop\.IBus\.(Shuangpin|ShuangPingPro)" "${legacy}"; then
        rm -f "${legacy}"
        echo "[install] Removed previous ${legacy} to avoid duplicate entries."
    fi
done

cat > "${XML_FILE}" <<EOF
<?xml version="1.0" encoding="utf-8"?>
<component>
	<name>org.freedesktop.IBus.XiaPin</name>
	<description>XiaPin (虾拼) - Pure-Go Chinese Shuangpin Input Method with Local AI</description>
	<exec>${EXEC_BIN} --ibus</exec>
	<version>0.1.0</version>
	<author>XiaPin</author>
	<license>MIT</license>
	<homepage>https://github.com/local/xiapin</homepage>
	<textdomain>xiapin</textdomain>
	<engines>
		<engine>
			<name>xiapin</name>
			<language>zh</language>
			<license>MIT</license>
			<author>XiaPin</author>
			<layout>us</layout>
			<longname>虾拼双拼 (XiaPin)</longname>
			<description>XiaPin (虾拼) - Pure-Go Chinese Shuangpin Input Method with Local AI</description>
			<rank>99</rank>
			<symbol>虾</symbol>
			<icon_prop_key>InputMode</icon_prop_key>
		</engine>
	</engines>
</component>
EOF

echo "[install] Wrote independent IBus component: ${XML_FILE}"
echo "[install] Existing IM configs (~/.config/fcitx*, /usr/share/ibus/component/*, ~/.xinputrc) were NOT modified."
echo "[install] Next: run '${SCRIPT_DIR}/restart-ibus.sh' to register XiaPin (虾拼) with IBus."
