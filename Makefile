GOPROXY ?= off
export GOPROXY

BIN_DIR := bin
DATA_DIR := data
DICT_FILE := $(DATA_DIR)/shuangpin.dict
C99_DIR := examples/dummy_c99
C99_LIB := $(C99_DIR)/libime_reranker.a
ROBERTA_DIR := models/roberta_c99
ROBERTA_LIB := $(ROBERTA_DIR)/libime_roberta.a
GPT2_DIR := models/gpt2_c99
GPT2_LIB := $(GPT2_DIR)/libime_gpt2.a

.PHONY: all build dict test bench cabi roberta gpt2 cbridge cbridge-gpt2 test-cbridge fcitx4 fcitx5 test-cabi mock-server rerank-eval install uninstall package clean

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

$(C99_LIB):
	$(MAKE) -C $(C99_DIR) libime_reranker.a

cabi: $(BIN_DIR) $(C99_LIB)
	CGO_ENABLED=1 go build -tags cabi -o $(BIN_DIR)/ime-cli ./cmd/ime-cli
	CGO_ENABLED=1 go build -tags cabi -o $(BIN_DIR)/ibus-engine-shuangpin ./frontend/ibus/cmd/ibus-engine-shuangpin

$(ROBERTA_LIB):
	$(MAKE) -C $(ROBERTA_DIR) libime_roberta.a

roberta: $(BIN_DIR) $(ROBERTA_LIB)
	CGO_LDFLAGS="$(CURDIR)/$(ROBERTA_LIB) -lm -lpthread" CGO_ENABLED=1 go build -tags "cabi cabi_custom" -o $(BIN_DIR)/ime-cli ./cmd/ime-cli
	CGO_LDFLAGS="$(CURDIR)/$(ROBERTA_LIB) -lm -lpthread" CGO_ENABLED=1 go build -tags "cabi cabi_custom" -o $(BIN_DIR)/ibus-engine-shuangpin ./frontend/ibus/cmd/ibus-engine-shuangpin

$(GPT2_LIB):
	$(MAKE) -C $(GPT2_DIR) libime_gpt2.a

gpt2: $(BIN_DIR) $(GPT2_LIB)
	CGO_LDFLAGS="$(CURDIR)/$(GPT2_LIB) -fopenmp -lm -lpthread" CGO_ENABLED=1 go build -tags "cabi cabi_custom" -o $(BIN_DIR)/ime-cli ./cmd/ime-cli
	CGO_LDFLAGS="$(CURDIR)/$(GPT2_LIB) -fopenmp -lm -lpthread" CGO_ENABLED=1 go build -tags "cabi cabi_custom" -o $(BIN_DIR)/ibus-engine-shuangpin ./frontend/ibus/cmd/ibus-engine-shuangpin

cbridge: $(BIN_DIR)
	CGO_ENABLED=1 go build -buildmode=c-shared -o $(BIN_DIR)/libxiapin.so ./frontend/cbridge

cbridge-gpt2: $(BIN_DIR) $(GPT2_LIB)
	CGO_LDFLAGS="$(CURDIR)/$(GPT2_LIB) -fopenmp -lm -lpthread" CGO_ENABLED=1 go build -buildmode=c-shared -tags "cabi cabi_custom" -o $(BIN_DIR)/libxiapin.so ./frontend/cbridge

test-cbridge: cbridge-gpt2
	cc -std=c99 -O2 -Wall -Wextra -Iinclude -o $(BIN_DIR)/test_cbridge frontend/cbridge/test_bridge.c -L$(BIN_DIR) -Wl,-rpath,'$$ORIGIN' -lxiapin
	@test -f $(DICT_FILE) || $(MAKE) dict
	./$(BIN_DIR)/test_cbridge $(DICT_FILE) /tmp/spp-cbridge-test-userdb
	rm -rf /tmp/spp-cbridge-test-userdb

fcitx4: cbridge-gpt2
	$(MAKE) -C frontend/fcitx4 all

fcitx5: cbridge-gpt2
	cmake -S frontend/fcitx5 -B frontend/fcitx5/build
	cmake --build frontend/fcitx5/build -j

test-cabi: $(C99_LIB)
	$(MAKE) -C $(C99_DIR) test
	CGO_ENABLED=1 go test -race -tags cabi ./...

mock-server: $(BIN_DIR)
	CGO_ENABLED=0 go build -o $(BIN_DIR)/mock-server ./examples/mock_server

dict: $(DATA_DIR) $(BIN_DIR)
	@test -x $(BIN_DIR)/dictbuild || go build -o $(BIN_DIR)/dictbuild ./tools/dictbuild
	./$(BIN_DIR)/dictbuild -out $(DICT_FILE)

test:
	go test ./...

bench: $(BIN_DIR)
	CGO_ENABLED=0 go build -o $(BIN_DIR)/bench ./bench
	@test -f $(DICT_FILE) || $(MAKE) dict
	./$(BIN_DIR)/bench -dict $(DICT_FILE)

rerank-eval: $(BIN_DIR)
	@test -f $(DICT_FILE) || $(MAKE) dict
	CGO_ENABLED=0 go build -o $(BIN_DIR)/rerank-eval ./bench/rerank_eval
	./$(BIN_DIR)/rerank-eval -dict $(DICT_FILE)

install:
	bash scripts/install.sh

uninstall:
	bash scripts/uninstall.sh

package:
	bash scripts/package.sh

clean:
	rm -rf $(BIN_DIR) dist
	$(MAKE) -C $(C99_DIR) clean
	$(MAKE) -C $(ROBERTA_DIR) clean
	$(MAKE) -C $(GPT2_DIR) clean
	$(MAKE) -C frontend/fcitx4 clean
