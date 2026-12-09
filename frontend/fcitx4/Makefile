CC ?= gcc
PKG_CONFIG ?= pkg-config
ROOT_DIR := ../..
BRIDGE_LIB := $(ROOT_DIR)/bin/libxiapin.so
LIB_INSTALL_DIR ?= $(HOME)/.local/lib
RPATH_FLAGS ?= -Wl,-rpath,'$(LIB_INSTALL_DIR)' -Wl,-rpath,'$$ORIGIN'

FCITX_CFLAGS := $(shell $(PKG_CONFIG) --cflags fcitx 2>/dev/null)
FCITX_LIBS := $(shell $(PKG_CONFIG) --libs fcitx 2>/dev/null)

.PHONY: all check-deps install uninstall clean

all: check-deps fcitx-xiapin.so

check-deps:
	@if ! $(PKG_CONFIG) --exists fcitx; then \
		echo "Error: Fcitx 4 development headers not found (pkg-config fcitx failed)."; \
		echo "Install with: sudo apt install fcitx-libs-dev"; \
		exit 1; \
	fi
	@if [ ! -f "$(BRIDGE_LIB)" ]; then \
		echo "Error: $(BRIDGE_LIB) not built yet. Run 'make cbridge' or 'make cbridge-gpt2' from repo root first."; \
		exit 1; \
	fi

fcitx-xiapin.so: fcitx-xiapin.c $(ROOT_DIR)/include/xiapin_bridge.h $(BRIDGE_LIB)
	$(CC) -std=c99 -O2 -fPIC -shared -Wall -Wextra \
		-I$(ROOT_DIR)/include $(FCITX_CFLAGS) \
		-o $@ fcitx-xiapin.c \
		-L$(ROOT_DIR)/bin $(RPATH_FLAGS) \
		-lxiapin $(FCITX_LIBS)

install: all
	@mkdir -p "$(LIB_INSTALL_DIR)"
	install -m 0755 "$(BRIDGE_LIB)" "$(LIB_INSTALL_DIR)/libxiapin.so"
	@ADDON_LIB_DIR="$$( $(PKG_CONFIG) --variable=libdir fcitx )/fcitx"; \
	 FCITX_PREFIX="$$( $(PKG_CONFIG) --variable=prefix fcitx )"; \
	 ADDON_CFG_DIR="$${FCITX_PREFIX:-/usr}/share/fcitx/addon"; \
	 DESC_CFG_DIR="$${FCITX_PREFIX:-/usr}/share/fcitx/configdesc"; \
	 echo "Install Fcitx4 addon (requires sudo for system Fcitx4 addon dirs):"; \
	 echo "  sudo install -m 0755 fcitx-xiapin.so $$ADDON_LIB_DIR/fcitx-xiapin.so"; \
	 echo "  sudo install -m 0644 fcitx-xiapin.conf $$ADDON_CFG_DIR/fcitx-xiapin.conf"; \
	 echo "  sudo install -m 0644 fcitx-xiapin.desc $$DESC_CFG_DIR/fcitx-xiapin.desc"; \
	 echo "Then run: fcitx -r"

clean:
	rm -f fcitx-xiapin.so
