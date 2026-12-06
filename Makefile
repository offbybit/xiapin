GOPROXY ?= off
export GOPROXY

BIN_DIR := bin
DATA_DIR := data
DICT_FILE := $(DATA_DIR)/shuangpin.dict

.PHONY: all build dict test bench install uninstall clean

all: build

$(BIN_DIR):
	mkdir -p $(BIN_DIR)

$(DATA_DIR):
	mkdir -p $(DATA_DIR)

build: $(BIN_DIR)
	go build -o $(BIN_DIR)/dictbuild ./tools/dictbuild
	go build -o $(BIN_DIR)/migrate ./tools/migrate
	CGO_ENABLED=0 go build -o $(BIN_DIR)/ime-cli ./cmd/ime-cli
	CGO_ENABLED=0 go build -o $(BIN_DIR)/ibus-engine-shuangpin ./frontend/ibus/cmd/ibus-engine-shuangpin

dict: $(DATA_DIR) $(BIN_DIR)
	@test -x $(BIN_DIR)/dictbuild || go build -o $(BIN_DIR)/dictbuild ./tools/dictbuild
	./$(BIN_DIR)/dictbuild -out $(DICT_FILE)

test:
	go test ./...

bench: $(BIN_DIR)
	CGO_ENABLED=0 go build -o $(BIN_DIR)/bench ./bench
	@test -f $(DICT_FILE) || $(MAKE) dict
	./$(BIN_DIR)/bench -dict $(DICT_FILE)

install:
	bash scripts/install.sh

uninstall:
	bash scripts/uninstall.sh

clean:
	rm -rf $(BIN_DIR)
