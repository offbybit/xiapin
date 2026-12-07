CC ?= gcc
AR ?= ar
ARCH_FLAGS ?= -march=native
CFLAGS := -std=c99 -O3 $(ARCH_FLAGS) -ffast-math -funroll-loops -fopenmp -Wall -Wextra -fPIC -I../../include
LDFLAGS := -fopenmp -lm -lpthread
WRAP_FLAGS := -Wl,--wrap=malloc -Wl,--wrap=calloc -Wl,--wrap=realloc -Wl,--wrap=free

.PHONY: all test clean

all: libime_gpt2.a

gpt2_reranker.o: gpt2_reranker.c ../../include/ime_reranker.h
	$(CC) $(CFLAGS) -c -o $@ $<

libime_gpt2.a: gpt2_reranker.o
	$(AR) rcs $@ $<

bench_gpt2: bench_gpt2.c libime_gpt2.a
	$(CC) $(CFLAGS) $(WRAP_FLAGS) -o $@ bench_gpt2.c libime_gpt2.a $(LDFLAGS)

test: bench_gpt2
	./bench_gpt2 ../../data/models/gpt2_distil_zh_q8.bin

clean:
	rm -f gpt2_reranker.o libime_gpt2.a bench_gpt2
