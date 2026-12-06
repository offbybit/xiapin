#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"

BIN_DIR="${HOME}/.local/bin"
DATA_DIR="${HOME}/.local/share/shuangpin"
IBUS_COMP_DIR="${HOME}/.local/share/ibus/component"
EXEC_BIN="${BIN_DIR}/ibus-engine-shuangpin"
XML_FILE="${IBUS_COMP_DIR}/shuangpingpro.xml"
LEGACY_XML_FILE="${IBUS_COMP_DIR}/shuangpin.xml"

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

if [[ -f "${LEGACY_XML_FILE}" ]] && grep -q "org.freedesktop.IBus.Shuangpin" "${LEGACY_XML_FILE}"; then
    rm -f "${LEGACY_XML_FILE}"
    echo "[install] Removed previous ${LEGACY_XML_FILE} to avoid duplicate entries."
fi

cat > "${XML_FILE}" <<EOF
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

echo "[install] Wrote independent IBus component: ${XML_FILE}"
echo "[install] Existing IM configs (~/.config/fcitx*, /usr/share/ibus/component/*, ~/.xinputrc) were NOT modified."
echo "[install] Next: run '${SCRIPT_DIR}/restart-ibus.sh' to register ShuangPingPro with IBus."
