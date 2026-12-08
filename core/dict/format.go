package dict

import (
	"encoding/binary"
	"errors"
	"strings"
	"unsafe"
)

const (
	// Magic is the 8-byte file signature for SHPBIND1 dictionaries.
	Magic = "SHPBIND1"
	// Version is the current binary dictionary format version.
	Version uint32 = 1
	// HeaderSize is the fixed 96-byte little-endian header size.
	HeaderSize = 96
)

var (
	ErrInvalidMagic   = errors.New("dict: invalid magic header")
	ErrInvalidVersion = errors.New("dict: unsupported format version")
	ErrCorruptFile    = errors.New("dict: corrupt or truncated file")
)

// header matches the 96-byte SHPBIND1 header in SPEC.md §4.1.1.
type header struct {
	Magic           [8]byte
	Version         uint32
	Flags           uint32
	SyllableCount   uint32
	WordCount       uint32
	TrieNodeCount   uint32
	PostingCount    uint32
	BigramCount     uint32
	Reserved        uint32
	OffSyllables    uint64
	OffStringPool   uint64
	StringPoolBytes uint64
	OffDAT          uint64
	OffPostings     uint64
	OffWordMeta     uint64
	OffBigrams      uint64
}

// syllableSlot is an 8-byte entry in the Syllable Table (1-indexed 1..SyllableCount).
// Bytes 0..6 hold the ASCII pinyin (null-padded) and byte 7 holds its length (1..7).
type syllableSlot [8]byte

// wordMeta is a 12-byte record indexed by wordID (0..WordCount-1).
// Entries are strictly sorted in UTF-8 lexicographical order of Text.
type wordMeta struct {
	TextOff     uint32
	TextLen     uint16
	Flags       uint16
	UnigramLogP float32
}

// datSlot is a 16-byte Double-Array Trie node.
// Root is index 0; empty sentinel Check == -1 (Check[0] == -1).
type datSlot struct {
	Base      int32
	Check     int32
	PostStart uint32
	PostCount uint32
}

// Posting flags stored in postingEntry.Flags (bitmask).
const (
	// PostingFlagExtended marks an entry sourced only from extended/open-phrase corpora.
	PostingFlagExtended uint8 = 1 << 0
	// PostingFlagRareReading marks an archaic or ultra-rare secondary reading of a character
	// (e.g. 而->neng, 不->fou, 说->shui, 大->dai, 的->di) so text-only Bigram and neural
	// rerankers cannot hijack the syllable using the character's primary-reading probability.
	PostingFlagRareReading uint8 = 1 << 1
)

// postingEntry is a 12-byte posting record pre-sorted descending by Score within a node.
type postingEntry struct {
	WordID    uint32
	Score     float32
	SyllCount uint8
	Flags     uint8
	Reserved  uint16
}

// bigramEntry is a 12-byte bigram record sorted lexicographically by (PrevWordID, NextWordID).
type bigramEntry struct {
	PrevWordID uint32
	NextWordID uint32
	LogProb    float32
}

// Compile-time struct size assertions.
const (
	_ = uint(0) - uint(unsafe.Sizeof(header{})-HeaderSize)
	_ = uint(0) - uint(unsafe.Sizeof(syllableSlot{})-8)
	_ = uint(0) - uint(unsafe.Sizeof(wordMeta{})-12)
	_ = uint(0) - uint(unsafe.Sizeof(datSlot{})-16)
	_ = uint(0) - uint(unsafe.Sizeof(postingEntry{})-12)
	_ = uint(0) - uint(unsafe.Sizeof(bigramEntry{})-12)
)

func encodeHeader(buf []byte, h header) {
	copy(buf[0:8], h.Magic[:])
	binary.LittleEndian.PutUint32(buf[8:12], h.Version)
	binary.LittleEndian.PutUint32(buf[12:16], h.Flags)
	binary.LittleEndian.PutUint32(buf[16:20], h.SyllableCount)
	binary.LittleEndian.PutUint32(buf[20:24], h.WordCount)
	binary.LittleEndian.PutUint32(buf[24:28], h.TrieNodeCount)
	binary.LittleEndian.PutUint32(buf[28:32], h.PostingCount)
	binary.LittleEndian.PutUint32(buf[32:36], h.BigramCount)
	binary.LittleEndian.PutUint32(buf[36:40], h.Reserved)
	binary.LittleEndian.PutUint64(buf[40:48], h.OffSyllables)
	binary.LittleEndian.PutUint64(buf[48:56], h.OffStringPool)
	binary.LittleEndian.PutUint64(buf[56:64], h.StringPoolBytes)
	binary.LittleEndian.PutUint64(buf[64:72], h.OffDAT)
	binary.LittleEndian.PutUint64(buf[72:80], h.OffPostings)
	binary.LittleEndian.PutUint64(buf[80:88], h.OffWordMeta)
	binary.LittleEndian.PutUint64(buf[88:96], h.OffBigrams)
}

func decodeHeader(buf []byte) (header, error) {
	var h header
	if len(buf) < HeaderSize {
		return h, ErrCorruptFile
	}
	copy(h.Magic[:], buf[0:8])
	if string(h.Magic[:]) != Magic {
		return h, ErrInvalidMagic
	}
	h.Version = binary.LittleEndian.Uint32(buf[8:12])
	if h.Version != Version {
		return h, ErrInvalidVersion
	}
	h.Flags = binary.LittleEndian.Uint32(buf[12:16])
	h.SyllableCount = binary.LittleEndian.Uint32(buf[16:20])
	h.WordCount = binary.LittleEndian.Uint32(buf[20:24])
	h.TrieNodeCount = binary.LittleEndian.Uint32(buf[24:28])
	h.PostingCount = binary.LittleEndian.Uint32(buf[28:32])
	h.BigramCount = binary.LittleEndian.Uint32(buf[32:36])
	h.Reserved = binary.LittleEndian.Uint32(buf[36:40])
	h.OffSyllables = binary.LittleEndian.Uint64(buf[40:48])
	h.OffStringPool = binary.LittleEndian.Uint64(buf[48:56])
	h.StringPoolBytes = binary.LittleEndian.Uint64(buf[56:64])
	h.OffDAT = binary.LittleEndian.Uint64(buf[64:72])
	h.OffPostings = binary.LittleEndian.Uint64(buf[72:80])
	h.OffWordMeta = binary.LittleEndian.Uint64(buf[80:88])
	h.OffBigrams = binary.LittleEndian.Uint64(buf[88:96])
	return h, nil
}

func align8(n uint64) uint64 {
	return (n + 7) &^ 7
}

// NormalizeSyllable normalizes a pinyin syllable into canonical form:
// lowercase ASCII, nv/lv/nve/lve use 'v', and ju/qu/xu/yu/jue/que/xue/yue use 'u'.
func NormalizeSyllable(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return ""
	}
	// Replace ü with v if encountered.
	if strings.ContainsRune(s, 'ü') {
		s = strings.ReplaceAll(s, "ü", "v")
	}
	switch s {
	case "nue":
		return "nve"
	case "lue":
		return "lve"
	case "nu":
		// Note: "nu" (努/怒/奴) is valid pinyin; do NOT rewrite nu -> nv.
		return "nu"
	case "lu":
		// "lu" (路/陆/录) is valid pinyin; do NOT rewrite lu -> lv.
		return "lu"
	case "jv":
		return "ju"
	case "qv":
		return "qu"
	case "xv":
		return "xu"
	case "yv":
		return "yu"
	case "jve":
		return "jue"
	case "qve":
		return "que"
	case "xve":
		return "xue"
	case "yve":
		return "yue"
	case "jvan":
		return "juan"
	case "qvan":
		return "quan"
	case "xvan":
		return "xuan"
	case "yvan":
		return "yuan"
	case "jvn":
		return "jun"
	case "qvn":
		return "qun"
	case "xvn":
		return "xun"
	case "yvn":
		return "yun"
	}
	return s
}
