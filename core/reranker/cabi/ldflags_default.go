//go:build cgo && cabi && !cabi_custom

package cabi

/*
#cgo LDFLAGS: ${SRCDIR}/../../../examples/dummy_c99/libime_reranker.a
*/
import "C"
