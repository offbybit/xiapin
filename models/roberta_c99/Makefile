CC ?= gcc
AR ?= ar
ARCH_FLAGS ?= -march=native
CFLAGS := -std=c99 -O3 $(ARCH_FLAGS) -ffast-math -funroll-loops -Wall -Wextra -fPIC -I../../include
LDFLAGS := -lm -lpthread
WRAP_FLAGS := -Wl,--wrap=malloc -Wl,--wrap=calloc -Wl,--wrap=realloc -Wl,--wrap=free

.PHONY: all test clean

all: libime_roberta.a

roberta_reranker.o: roberta_reranker.c ../../include/ime_reranker.h
	$(CC) $(CFLAGS) -c -o $@ $<

libime_roberta.a: roberta_reranker.o
	$(AR) rcs $@ $<

bench_roberta: bench_roberta.c libime_roberta.a
	$(CC) $(CFLAGS) $(WRAP_FLAGS) -o $@ bench_roberta.c libime_roberta.a $(LDFLAGS)

test: bench_roberta
	./bench_roberta ../../data/models/roberta_zh_l4_h256.bin

clean:
	rm -f roberta_reranker.o libime_roberta.a bench_roberta
