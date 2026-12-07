CC ?= gcc
PKG_CONFIG ?= pkg-config
ROOT_DIR := ../..
BRIDGE_LIB := $(ROOT_DIR)/bin/libshuangpingpro.so
LIB_INSTALL_DIR ?= $(HOME)/.local/lib

FCITX_CFLAGS := $(shell $(PKG_CONFIG) --cflags fcitx 2>/dev/null)
FCITX_LIBS := $(shell $(PKG_CONFIG) --libs fcitx 2>/dev/null)

.PHONY: all check-deps install uninstall clean

all: check-deps fcitx-shuangpingpro.so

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

fcitx-shuangpingpro.so: fcitx-shuangpingpro.c $(ROOT_DIR)/include/shuangpingpro_bridge.h $(BRIDGE_LIB)
	$(CC) -std=c99 -O2 -fPIC -shared -Wall -Wextra \
		-I$(ROOT_DIR)/include $(FCITX_CFLAGS) \
		-o $@ fcitx-shuangpingpro.c \
		-L$(ROOT_DIR)/bin -Wl,-rpath,'$(LIB_INSTALL_DIR)' -Wl,-rpath,'$$ORIGIN' \
		-lshuangpingpro $(FCITX_LIBS)

install: all
	@mkdir -p "$(LIB_INSTALL_DIR)"
	install -m 0755 "$(BRIDGE_LIB)" "$(LIB_INSTALL_DIR)/libshuangpingpro.so"
	@ADDON_LIB_DIR="$$( $(PKG_CONFIG) --variable=libdir fcitx )/fcitx"; \
	 ADDON_CFG_DIR="$$( $(PKG_CONFIG) --variable=pkgdatadir fcitx )/addon"; \
	 echo "Install Fcitx4 addon (requires sudo for system Fcitx4 addon dirs):"; \
	 echo "  sudo install -m 0755 fcitx-shuangpingpro.so $$ADDON_LIB_DIR/fcitx-shuangpingpro.so"; \
	 echo "  sudo install -m 0644 fcitx-shuangpingpro.conf $$ADDON_CFG_DIR/fcitx-shuangpingpro.conf"; \
	 echo "Then run: fcitx -r"

clean:
	rm -f fcitx-shuangpingpro.so
