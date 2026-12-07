CC ?= gcc
AR ?= ar
CFLAGS := -std=c99 -O2 -fPIC -Wall -Wextra -Werror -pedantic -I../../include
WRAP_LDFLAGS := -Wl,--wrap=malloc -Wl,--wrap=calloc -Wl,--wrap=realloc -Wl,--wrap=free

.PHONY: all test clean

all: libime_reranker.a bench_c99

dummy_reranker.o: dummy_reranker.c ../../include/ime_reranker.h
	$(CC) $(CFLAGS) -c dummy_reranker.c -o dummy_reranker.o

libime_reranker.a: dummy_reranker.o
	$(AR) rcs libime_reranker.a dummy_reranker.o

bench_c99: bench_c99.c libime_reranker.a ../../include/ime_reranker.h
	$(CC) $(CFLAGS) bench_c99.c libime_reranker.a $(WRAP_LDFLAGS) -o bench_c99

test: libime_reranker.a bench_c99
	./bench_c99

clean:
	rm -f dummy_reranker.o libime_reranker.a bench_c99
