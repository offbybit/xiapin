#!/usr/bin/env bash
set -euo pipefail
umask 022

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"
cd "${REPO_ROOT}"

VERSION="${VERSION:-$(tr -d '[:space:]' < "${REPO_ROOT}/VERSION")}"
ARCH="${ARCH:-amd64}"
ARCH_FLAGS="${ARCH_FLAGS:--march=x86-64-v3}"
INCLUDE_ASSETS="${INCLUDE_ASSETS:-1}"

DIST_DIR="${REPO_ROOT}/dist/v${VERSION}"
STAGE_DIR="$(mktemp -d /tmp/xiapin-pkg-XXXXXX)"
trap 'rm -rf "${STAGE_DIR}"' EXIT

mkdir -p "${DIST_DIR}"

echo "[package] Building XiaPin v${VERSION} (${ARCH}, ARCH_FLAGS=${ARCH_FLAGS})..."

# 1. Build portable C99 INT8 GPT-2 static library + Go binaries + C-shared bridge
make -C models/gpt2_c99 clean >/dev/null
make -C models/gpt2_c99 ARCH_FLAGS="${ARCH_FLAGS}" libime_gpt2.a

export GOPROXY="${GOPROXY:-off}"
GPT2_LIB="${REPO_ROOT}/models/gpt2_c99/libime_gpt2.a"
mkdir -p "${REPO_ROOT}/bin"

go build -ldflags="-s -w" -o "${REPO_ROOT}/bin/dictbuild" ./tools/dictbuild
go build -ldflags="-s -w" -o "${REPO_ROOT}/bin/migrate" ./tools/migrate
CGO_LDFLAGS="${GPT2_LIB} -fopenmp -lm -lpthread" CGO_ENABLED=1 \
  go build -ldflags="-s -w" -tags "cabi cabi_custom" -o "${REPO_ROOT}/bin/ime-cli" ./cmd/ime-cli
CGO_LDFLAGS="${GPT2_LIB} -fopenmp -lm -lpthread" CGO_ENABLED=1 \
  go build -ldflags="-s -w" -tags "cabi cabi_custom" -o "${REPO_ROOT}/bin/ibus-engine-shuangpin" ./frontend/ibus/cmd/ibus-engine-shuangpin
CGO_LDFLAGS="${GPT2_LIB} -fopenmp -lm -lpthread" CGO_ENABLED=1 \
  go build -ldflags="-s -w" -buildmode=c-shared -tags "cabi cabi_custom" -o "${REPO_ROOT}/bin/libxiapin.so" ./frontend/cbridge

HAS_FCITX4=0
if pkg-config --exists fcitx 2>/dev/null; then
  HAS_FCITX4=1
fi

# 2. Build portable tarball: xiapin-v<VERSION>-linux-<ARCH>.tar.gz
TAR_ROOT="${STAGE_DIR}/xiapin-v${VERSION}-linux-${ARCH}"
mkdir -p "${TAR_ROOT}"/{bin,lib,include,config,fcitx4,docs}

install -m 0755 "${REPO_ROOT}/bin/ibus-engine-shuangpin" "${TAR_ROOT}/bin/ibus-engine-shuangpin"
install -m 0755 "${REPO_ROOT}/bin/ime-cli"               "${TAR_ROOT}/bin/ime-cli"
install -m 0755 "${REPO_ROOT}/bin/dictbuild"             "${TAR_ROOT}/bin/dictbuild"
install -m 0755 "${REPO_ROOT}/bin/migrate"               "${TAR_ROOT}/bin/migrate"
install -m 0755 "${REPO_ROOT}/bin/libxiapin.so"          "${TAR_ROOT}/lib/libxiapin.so"
install -m 0644 "${REPO_ROOT}/include/xiapin_bridge.h"   "${TAR_ROOT}/include/xiapin_bridge.h"
install -m 0644 "${REPO_ROOT}/include/ime_reranker.h"    "${TAR_ROOT}/include/ime_reranker.h"
install -m 0644 "${REPO_ROOT}/config/config.example.json" "${TAR_ROOT}/config/config.example.json"
install -m 0644 "${REPO_ROOT}/README.md"                 "${TAR_ROOT}/README.md"
install -m 0644 "${REPO_ROOT}/LICENSE"                   "${TAR_ROOT}/LICENSE"
install -m 0644 "${REPO_ROOT}/CHANGELOG.md"              "${TAR_ROOT}/CHANGELOG.md"
install -m 0644 "${REPO_ROOT}/docs/development.md"       "${TAR_ROOT}/docs/development.md"
install -m 0644 "${REPO_ROOT}/docs/ai_integration.md"    "${TAR_ROOT}/docs/ai_integration.md"

if [[ "${HAS_FCITX4}" == "1" ]]; then
  make -C "${REPO_ROOT}/frontend/fcitx4" clean >/dev/null
  make -C "${REPO_ROOT}/frontend/fcitx4" \
    RPATH_FLAGS="-Wl,-rpath,'\$\$ORIGIN' -Wl,-rpath,'/usr/local/lib' -Wl,-rpath,'/usr/lib/x86_64-linux-gnu'" \
    fcitx-xiapin.so
  install -m 0755 "${REPO_ROOT}/frontend/fcitx4/fcitx-xiapin.so"   "${TAR_ROOT}/fcitx4/fcitx-xiapin.so"
  install -m 0644 "${REPO_ROOT}/frontend/fcitx4/fcitx-xiapin.conf" "${TAR_ROOT}/fcitx4/fcitx-xiapin.conf"
  install -m 0644 "${REPO_ROOT}/frontend/fcitx4/fcitx-xiapin.desc" "${TAR_ROOT}/fcitx4/fcitx-xiapin.desc"
fi

cat > "${TAR_ROOT}/install.sh" <<'INSTALL_EOF'
#!/usr/bin/env bash
set -euo pipefail
umask 022

PKG_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
MODE="${1:---ibus}"

LOCAL_BIN="${HOME}/.local/bin"
LOCAL_LIB="${HOME}/.local/lib"
DATA_DIR="${HOME}/.local/share/xiapin"
CFG_DIR="${HOME}/.config/xiapin"
IBUS_COMP_DIR="${HOME}/.local/share/ibus/component"

mkdir -p "${LOCAL_BIN}" "${LOCAL_LIB}" "${DATA_DIR}" "${CFG_DIR}"

install -m 0755 "${PKG_DIR}/bin/ibus-engine-shuangpin" "${LOCAL_BIN}/ibus-engine-shuangpin"
install -m 0755 "${PKG_DIR}/bin/ime-cli"               "${LOCAL_BIN}/ime-cli"
install -m 0755 "${PKG_DIR}/bin/dictbuild"             "${LOCAL_BIN}/dictbuild"
install -m 0755 "${PKG_DIR}/bin/migrate"               "${LOCAL_BIN}/migrate"
install -m 0755 "${PKG_DIR}/lib/libxiapin.so"          "${LOCAL_LIB}/libxiapin.so"

if [[ ! -f "${CFG_DIR}/config.json" ]]; then
  install -m 0644 "${PKG_DIR}/config/config.example.json" "${CFG_DIR}/config.json"
  echo "[xiapin] Wrote default config to ${CFG_DIR}/config.json"
fi

if [[ "${MODE}" == "--ibus" || "${MODE}" == "--all" ]]; then
  mkdir -p "${IBUS_COMP_DIR}"
  cat > "${IBUS_COMP_DIR}/xiapin.xml" <<EOF
<?xml version="1.0" encoding="utf-8"?>
<component>
  <name>org.freedesktop.IBus.XiaPin</name>
  <description>XiaPin (虾拼) Pure-Go Shuangpin IME with Local AI</description>
  <exec>${LOCAL_BIN}/ibus-engine-shuangpin --ibus</exec>
  <version>__XIAPIN_VERSION__</version>
  <author>XiaPin Contributors</author>
  <license>MIT</license>
  <homepage>https://github.com/xiapin/xiapin</homepage>
  <textdomain>xiapin</textdomain>
  <engines>
    <engine>
      <name>xiapin</name>
      <language>zh_CN</language>
      <license>MIT</license>
      <author>XiaPin Contributors</author>
      <layout>us</layout>
      <longname>虾拼 (XiaPin)</longname>
      <description>XiaPin (虾拼) Chinese Shuangpin Input Method</description>
      <rank>80</rank>
      <symbol>虾</symbol>
    </engine>
  </engines>
</component>
EOF
  echo "[xiapin] Installed IBus component: ${IBUS_COMP_DIR}/xiapin.xml"
  echo "[xiapin] Restart IBus with: IBUS_COMPONENT_PATH=\"\$HOME/.local/share/ibus/component:/usr/share/ibus/component\" ibus-daemon -drx"
fi

if [[ "${MODE}" == "--fcitx4" || "${MODE}" == "--all" ]]; then
  if [[ -f "${PKG_DIR}/fcitx4/fcitx-xiapin.so" ]]; then
    echo "[xiapin] To complete Fcitx 4 system plugin installation, run:"
    echo "  sudo install -m 0755 \"${PKG_DIR}/lib/libxiapin.so\" /usr/lib/x86_64-linux-gnu/libxiapin.so"
    echo "  sudo install -m 0755 \"${PKG_DIR}/fcitx4/fcitx-xiapin.so\" /usr/lib/x86_64-linux-gnu/fcitx/fcitx-xiapin.so"
    echo "  sudo install -m 0644 \"${PKG_DIR}/fcitx4/fcitx-xiapin.conf\" /usr/share/fcitx/addon/fcitx-xiapin.conf"
    echo "  sudo install -m 0644 \"${PKG_DIR}/fcitx4/fcitx-xiapin.desc\" /usr/share/fcitx/configdesc/fcitx-xiapin.desc"
    echo "  sudo ldconfig && fcitx -r"
  else
    echo "[xiapin] Fcitx 4 plugin not included in this archive."
  fi
fi

if [[ ! -f "${DATA_DIR}/shuangpin.dict" ]]; then
  echo "[xiapin] Note: Place shuangpin.dict into ${DATA_DIR}/shuangpin.dict (or run '${LOCAL_BIN}/dictbuild -out ${DATA_DIR}/shuangpin.dict')."
fi
if [[ ! -f "${DATA_DIR}/gpt2_distil_zh_q8.bin" ]]; then
  echo "[xiapin] Note: For local AI reranking, place gpt2_distil_zh_q8.bin into ${DATA_DIR}/gpt2_distil_zh_q8.bin."
fi
INSTALL_EOF
sed -i "s/__XIAPIN_VERSION__/${VERSION}/g" "${TAR_ROOT}/install.sh"
chmod 0755 "${TAR_ROOT}/install.sh"

TAR_OUT="${DIST_DIR}/xiapin-v${VERSION}-linux-${ARCH}.tar.gz"
tar -C "${STAGE_DIR}" -czf "${TAR_OUT}" "xiapin-v${VERSION}-linux-${ARCH}"
echo "[package] Created ${TAR_OUT}"

# 3. Build Debian/Ubuntu/Linux Mint .deb package (rootless via dpkg-deb)
if command -v dpkg-deb >/dev/null 2>&1; then
  DEB_ROOT="${STAGE_DIR}/deb"
  mkdir -p \
    "${DEB_ROOT}/DEBIAN" \
    "${DEB_ROOT}/usr/bin" \
    "${DEB_ROOT}/usr/libexec" \
    "${DEB_ROOT}/usr/lib/x86_64-linux-gnu" \
    "${DEB_ROOT}/usr/share/ibus/component" \
    "${DEB_ROOT}/usr/share/doc/xiapin"

  install -m 0755 "${REPO_ROOT}/bin/ibus-engine-shuangpin" "${DEB_ROOT}/usr/libexec/ibus-engine-xiapin"
  install -m 0755 "${REPO_ROOT}/bin/ime-cli"               "${DEB_ROOT}/usr/bin/ime-cli"
  install -m 0755 "${REPO_ROOT}/bin/dictbuild"             "${DEB_ROOT}/usr/bin/xiapin-dictbuild"
  install -m 0755 "${REPO_ROOT}/bin/migrate"               "${DEB_ROOT}/usr/bin/xiapin-migrate"
  install -m 0755 "${REPO_ROOT}/bin/libxiapin.so"          "${DEB_ROOT}/usr/lib/x86_64-linux-gnu/libxiapin.so"

  cat > "${DEB_ROOT}/usr/share/ibus/component/xiapin.xml" <<EOF
<?xml version="1.0" encoding="utf-8"?>
<component>
  <name>org.freedesktop.IBus.XiaPin</name>
  <description>XiaPin (虾拼) Pure-Go Shuangpin IME with Local AI</description>
  <exec>/usr/libexec/ibus-engine-xiapin --ibus</exec>
  <version>${VERSION}</version>
  <author>XiaPin Contributors</author>
  <license>MIT</license>
  <homepage>https://github.com/xiapin/xiapin</homepage>
  <textdomain>xiapin</textdomain>
  <engines>
    <engine>
      <name>xiapin</name>
      <language>zh_CN</language>
      <license>MIT</license>
      <author>XiaPin Contributors</author>
      <layout>us</layout>
      <longname>虾拼 (XiaPin)</longname>
      <description>XiaPin (虾拼) Chinese Shuangpin Input Method</description>
      <rank>80</rank>
      <symbol>虾</symbol>
    </engine>
  </engines>
</component>
EOF
  chmod 0644 "${DEB_ROOT}/usr/share/ibus/component/xiapin.xml"

  if [[ "${HAS_FCITX4}" == "1" ]]; then
    mkdir -p "${DEB_ROOT}/usr/lib/x86_64-linux-gnu/fcitx" "${DEB_ROOT}/usr/share/fcitx/addon" "${DEB_ROOT}/usr/share/fcitx/configdesc"
    make -C "${REPO_ROOT}/frontend/fcitx4" clean >/dev/null
    make -C "${REPO_ROOT}/frontend/fcitx4" RPATH_FLAGS="" fcitx-xiapin.so
    install -m 0755 "${REPO_ROOT}/frontend/fcitx4/fcitx-xiapin.so"   "${DEB_ROOT}/usr/lib/x86_64-linux-gnu/fcitx/fcitx-xiapin.so"
    install -m 0644 "${REPO_ROOT}/frontend/fcitx4/fcitx-xiapin.conf" "${DEB_ROOT}/usr/share/fcitx/addon/fcitx-xiapin.conf"
    install -m 0644 "${REPO_ROOT}/frontend/fcitx4/fcitx-xiapin.desc" "${DEB_ROOT}/usr/share/fcitx/configdesc/fcitx-xiapin.desc"
  fi

  install -m 0644 "${REPO_ROOT}/README.md"                 "${DEB_ROOT}/usr/share/doc/xiapin/README.md"
  install -m 0644 "${REPO_ROOT}/LICENSE"                   "${DEB_ROOT}/usr/share/doc/xiapin/copyright"
  install -m 0644 "${REPO_ROOT}/CHANGELOG.md"              "${DEB_ROOT}/usr/share/doc/xiapin/CHANGELOG.md"
  install -m 0644 "${REPO_ROOT}/config/config.example.json" "${DEB_ROOT}/usr/share/doc/xiapin/config.example.json"

  INSTALLED_KB="$(du -sk "${DEB_ROOT}/usr" | awk '{print $1}')"
  cat > "${DEB_ROOT}/DEBIAN/control" <<EOF
Package: xiapin
Version: ${VERSION}
Section: utils
Priority: optional
Architecture: ${ARCH}
Installed-Size: ${INSTALLED_KB}
Depends: libc6 (>= 2.34), libgomp1
Suggests: ibus, fcitx-bin
Maintainer: XiaPin Contributors <xiapin@users.noreply.github.com>
Description: XiaPin (虾拼) - High-Performance Go + C99 Chinese Shuangpin IME
 XiaPin is a Linux Chinese Shuangpin input method written in pure Go and pure C99,
 supporting IBus and Fcitx 4, with a memory-mapped SHPBIND1 dictionary engine and
 an optional zero-Python pure-C99 INT8 causal GPT-2 contextual candidate reranker.
EOF

  cat > "${DEB_ROOT}/DEBIAN/postinst" <<'POSTINST_EOF'
#!/bin/sh
set -e
if [ "$1" = "configure" ]; then
    ldconfig >/dev/null 2>&1 || true
fi
POSTINST_EOF
  cat > "${DEB_ROOT}/DEBIAN/postrm" <<'POSTRM_EOF'
#!/bin/sh
set -e
if [ "$1" = "remove" ] || [ "$1" = "purge" ]; then
    ldconfig >/dev/null 2>&1 || true
fi
POSTRM_EOF
  chmod 0755 "${DEB_ROOT}/DEBIAN" "${DEB_ROOT}/DEBIAN/postinst" "${DEB_ROOT}/DEBIAN/postrm"
  chmod 0644 "${DEB_ROOT}/DEBIAN/control"
  find "${DEB_ROOT}/usr" -type d -exec chmod 0755 {} +

  DEB_OUT="${DIST_DIR}/xiapin_${VERSION}_${ARCH}.deb"
  dpkg-deb --root-owner-group --build "${DEB_ROOT}" "${DEB_OUT}" >/dev/null
  echo "[package] Created ${DEB_OUT}"
fi

# 4. Separate dictionary and model asset packs (optional, included if built locally)
if [[ "${INCLUDE_ASSETS}" == "1" ]]; then
  if [[ -f "${REPO_ROOT}/data/shuangpin.dict" ]]; then
    DICT_STAGE="${STAGE_DIR}/xiapin-data-rime-ice-v${VERSION}"
    mkdir -p "${DICT_STAGE}"
    cp "${REPO_ROOT}/data/shuangpin.dict" "${DICT_STAGE}/shuangpin.dict"
    cat > "${DICT_STAGE}/README.txt" <<'EOF'
XiaPin (虾拼) 2.26M-Word Modern Chinese Shuangpin Dictionary (SHPBIND1, rime-ice)

Install:
  mkdir -p ~/.local/share/xiapin
  install -m 0644 shuangpin.dict ~/.local/share/xiapin/shuangpin.dict
EOF
    DICT_TAR="${DIST_DIR}/xiapin-data-rime-ice-v${VERSION}.tar.gz"
    tar -C "${STAGE_DIR}" -czf "${DICT_TAR}" "xiapin-data-rime-ice-v${VERSION}"
    echo "[package] Created ${DICT_TAR}"
  fi

  if [[ -f "${REPO_ROOT}/data/models/gpt2_distil_zh_q8.bin" ]]; then
    MODEL_STAGE="${STAGE_DIR}/xiapin-model-gpt2-zh-q8-v${VERSION}"
    mkdir -p "${MODEL_STAGE}"
    cp "${REPO_ROOT}/data/models/gpt2_distil_zh_q8.bin" "${MODEL_STAGE}/gpt2_distil_zh_q8.bin"
    cat > "${MODEL_STAGE}/README.txt" <<'EOF'
XiaPin (虾拼) Pure-C99 INT8 Causal Chinese GPT-2 Reranker Model (~57 MiB)
Derived from uer/gpt2-distil-chinese-cluecorpussmall (quantized row-wise INT8).

Install:
  mkdir -p ~/.local/share/xiapin
  install -m 0644 gpt2_distil_zh_q8.bin ~/.local/share/xiapin/gpt2_distil_zh_q8.bin
EOF
    MODEL_TAR="${DIST_DIR}/xiapin-model-gpt2-zh-q8-v${VERSION}.tar.gz"
    tar -C "${STAGE_DIR}" -czf "${MODEL_TAR}" "xiapin-model-gpt2-zh-q8-v${VERSION}"
    echo "[package] Created ${MODEL_TAR}"
  fi
fi

# 5. Restore local dev fcitx4 build with ~/.local/lib rpath for developer convenience
if [[ "${HAS_FCITX4}" == "1" ]]; then
  make -C "${REPO_ROOT}/frontend/fcitx4" clean >/dev/null
  make -C "${REPO_ROOT}/frontend/fcitx4" all >/dev/null
fi

# 6. Generate SHA256SUMS.txt
(cd "${DIST_DIR}" && sha256sum *.tar.gz *.deb 2>/dev/null | sort -k2 > SHA256SUMS.txt)
echo "[package] Checksums written to ${DIST_DIR}/SHA256SUMS.txt"
ls -lh "${DIST_DIR}"
