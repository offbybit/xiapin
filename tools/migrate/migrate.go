package main

import (
	"bufio"
	"bytes"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	_ "github.com/mattn/go-sqlite3"

	"shuangpin/core"
	"shuangpin/core/dict"
	"shuangpin/core/userdb"
)

// Format identifies a supported third-party user dictionary format.
type Format string

const (
	FormatAuto      Format = "auto"
	FormatFcitx     Format = "fcitx"
	FormatSunPinyin Format = "sunpinyin"
	FormatIBus      Format = "ibus"
	FormatRime      Format = "rime"
)

// Options configures a lossless migration run.
type Options struct {
	From Format
	Src  string
	Out  string
}

// Report summarizes migration counts.
type Report struct {
	DetectedFormat Format
	ParsedEntries  int
	UniqueEntries  int
	UserDBEntries  int
}

// Ordered 412 canonical syllables matching /usr/share/fcitx/pinyin/pybase.mb PYFA indices 0..411.
var fcitxPYFA = [412]string{
	"zha", "zhai", "zhan", "zhang", "zhao", "zhe", "zhen", "zheng", "zhi", "zhong", "zhou", "zhu",
	"zhua", "zhuai", "zhuan", "zhuang", "zhui", "zhun", "zhuo", "za", "zai", "zan", "zang", "zao",
	"ze", "zei", "zen", "zeng", "zi", "zong", "zou", "zu", "zuan", "zui", "zun", "zuo",
	"ya", "yan", "yang", "yao", "ye", "yi", "yin", "ying", "yo", "yong", "you", "yu",
	"yuan", "yue", "yun", "xi", "xia", "xian", "xiang", "xiao", "xie", "xin", "xing", "xiong",
	"xiu", "xu", "xuan", "xue", "xun", "wa", "wai", "wan", "wang", "wei", "wen", "weng",
	"wo", "wu", "ta", "tai", "tan", "tang", "tao", "te", "tei", "teng", "ti", "tian",
	"tiao", "tie", "ting", "tong", "tou", "tu", "tuan", "tui", "tun", "tuo", "sha", "shai",
	"shan", "shang", "shao", "she", "shei", "shen", "sheng", "shi", "shou", "shu", "shua", "shuai",
	"shuan", "shuang", "shui", "shun", "shuo", "sa", "sai", "san", "sang", "sao", "se", "sen",
	"seng", "si", "song", "sou", "su", "suan", "sui", "sun", "suo", "ran", "rang", "rao",
	"re", "ren", "reng", "ri", "rong", "rou", "ru", "ruan", "rui", "run", "ruo", "qi",
	"qia", "qian", "qiang", "qiao", "qie", "qin", "qing", "qiong", "qiu", "qu", "quan", "que",
	"qun", "pa", "pai", "pan", "pang", "pao", "pei", "pen", "peng", "pi", "pian", "piao",
	"pie", "pin", "ping", "po", "pou", "pu", "ou", "o", "ng", "n", "na", "nai",
	"nan", "nang", "nao", "ne", "nei", "nen", "neng", "ni", "nian", "niang", "niao", "nie",
	"nin", "ning", "niu", "nong", "nou", "nu", "nuan", "nve", "nuo", "nv", "nve", "m",
	"ma", "mai", "man", "mang", "mao", "me", "mei", "men", "meng", "mi", "mian", "miao",
	"mie", "min", "ming", "miu", "mo", "mou", "mu", "la", "lai", "lan", "lang", "lao",
	"le", "lei", "leng", "li", "lia", "lian", "liang", "liao", "lie", "lin", "ling", "liu",
	"lo", "long", "lou", "lu", "luan", "lve", "lun", "luo", "lv", "lve", "ka", "kai",
	"kan", "kang", "kao", "ke", "kei", "ken", "keng", "kong", "kou", "ku", "kua", "kuai",
	"kuan", "kuang", "kui", "kun", "kuo", "ji", "jia", "jian", "jiang", "jiao", "jie", "jin",
	"jing", "jiong", "jiu", "ju", "juan", "jue", "jun", "ha", "hai", "han", "hang", "hao",
	"he", "hei", "hen", "heng", "hong", "hou", "hu", "hua", "huai", "huan", "huang", "hui",
	"hun", "huo", "ga", "gai", "gan", "gang", "gao", "ge", "gei", "gen", "geng", "gong",
	"gou", "gu", "gua", "guai", "guan", "guang", "gui", "gun", "guo", "fa", "fan", "fang",
	"fei", "fen", "feng", "fo", "fou", "fu", "er", "en", "ei", "e", "da", "dai",
	"dan", "dang", "dao", "de", "dei", "den", "deng", "di", "dia", "dian", "diao", "die",
	"ding", "diu", "dong", "dou", "du", "duan", "dui", "dun", "duo", "cha", "chai", "chan",
	"chang", "chao", "che", "chen", "cheng", "chi", "chong", "chou", "chu", "chuai", "chuan", "chuang",
	"chui", "chun", "chuo", "ca", "cai", "can", "cang", "cao", "ce", "cen", "ceng", "ci",
	"cong", "cou", "cu", "cuan", "cui", "cun", "cuo", "ba", "bai", "ban", "bang", "bao",
	"bei", "ben", "beng", "bi", "bian", "biao", "bie", "bin", "bing", "bo", "bu", "ao",
	"ang", "an", "ai", "a",
}

var fcitxInitMap = map[byte]string{
	'A': "zh", 'B': "z", 'C': "y", 'D': "x", 'E': "w", 'F': "t",
	'G': "sh", 'H': "s", 'I': "r", 'J': "q", 'K': "p",
	'O': "n", 'P': "m", 'Q': "l", 'R': "k", 'S': "j", 'T': "h",
	'U': "g", 'V': "f", 'a': "d", 'b': "ch", 'c': "c", 'd': "b",
}

var fcitxZeroMap = map[string]string{
	"L ": "ou", "M ": "o", "N ": "ng", "O ": "n", "P ": "m",
	"W ": "er", "X ": "en", "Y ": "ei", "Z ": "e",
	"e ": "ao", "f ": "ang", "g ": "an", "h ": "ai", "i ": "a",
}

var fcitxFinalMap = map[byte]string{
	'A': "a", 'B': "ai", 'C': "an", 'D': "ang", 'E': "ao", 'F': "e",
	'G': "ei", 'H': "en", 'I': "eng", 'J': "i", 'K': "ia", 'L': "ian",
	'M': "iang", 'N': "iao", 'O': "ie", 'P': "in", 'Q': "ing", 'R': "iong",
	'S': "iu", 'T': "o", 'U': "ong", 'V': "ou", 'W': "u", 'X': "ua",
	'Y': "uai", 'Z': "uan", 'a': "uang", 'b': "ue", 'c': "ui", 'd': "un",
	'e': "uo", 'f': "v", 'g': "ve",
}

func fcitxCodeToSyllable(code string) (string, bool) {
	if len(code) != 2 {
		return "", false
	}
	if z, ok := fcitxZeroMap[code]; ok {
		return z, true
	}
	ini, ok1 := fcitxInitMap[code[0]]
	fin, ok2 := fcitxFinalMap[code[1]]
	if !ok1 || !ok2 {
		return "", false
	}
	if (ini == "n" || ini == "l") && (fin == "ue" || fin == "ve") {
		fin = "ve"
	} else if (ini == "j" || ini == "q" || ini == "x" || ini == "y") && (fin == "ue" || fin == "ve") {
		fin = "ue"
	} else if (ini == "j" || ini == "q" || ini == "x" || ini == "y") && fin == "v" {
		fin = "u"
	}
	return dict.NormalizeSyllable(ini + fin), true
}

// SunPinyin CPinyinData tables verified from libsunpinyin.so.3.
var sunInitials = []string{
	"", "b", "p", "m", "f", "d", "t", "n", "l", "g", "k", "h",
	"j", "q", "x", "zh", "ch", "sh", "r", "z", "c", "s", "y", "w", "hm",
}

var sunFinals = []string{
	"", "a", "o", "e", "ai", "ei", "ao", "ou", "an", "en", "ang", "eng", "er",
	"i", "ia", "ie", "iao", "iu", "ian", "in", "iang", "ing",
	"u", "ua", "uo", "uai", "ui", "uan", "un", "uang", "ong",
	"v", "ve", "ue", "iong", "ng",
}

var pyzyInitials = [24]string{
	"", "b", "c", "ch", "d", "f", "g", "h",
	"j", "k", "l", "m", "n", "p", "q", "r",
	"s", "sh", "t", "w", "x", "y", "z", "zh",
}

var pyzyFinals = map[int]string{
	24: "a", 25: "ai", 26: "an", 27: "ang", 28: "ao",
	29: "e", 30: "ei", 31: "en", 32: "eng", 33: "er",
	34: "i", 35: "ia", 36: "ian", 37: "iang", 38: "iao",
	39: "ie", 40: "in", 41: "ing", 42: "iong", 43: "iu",
	44: "o", 45: "ong", 46: "ou",
	47: "u", 48: "ua", 49: "uai", 50: "uan", 51: "uang",
	52: "ue", 53: "ui", 54: "un", 55: "uo", 56: "v",
}

func pyzySyllable(s, y int) (string, bool) {
	if s < 0 || s >= len(pyzyInitials) {
		return "", false
	}
	ini := pyzyInitials[s]
	switch y {
	case 0:
		if s == 11 {
			return "m", true
		}
		if s == 12 {
			return "ng", true
		}
		return "", false
	case 11:
		if s == 7 {
			return "hm", true
		}
		return "", false
	default:
		fin, ok := pyzyFinals[y]
		if !ok {
			return "", false
		}
		if y == 52 {
			if ini == "n" || ini == "l" {
				fin = "ve"
			} else {
				fin = "ue"
			}
		} else if y == 56 {
			if ini == "n" || ini == "l" {
				fin = "v"
			} else {
				fin = "u"
			}
		}
		return dict.NormalizeSyllable(ini + fin), true
	}
}

func openSQLiteReadOnly(path string) (*sql.DB, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	return sql.Open("sqlite3", fmt.Sprintf("file:%s?mode=ro", abs))
}

// DetectFormat inspects src read-only to classify its user dictionary format.
func DetectFormat(src string) (Format, error) {
	f, err := os.Open(src)
	if err != nil {
		return "", err
	}
	var head [64]byte
	n, _ := f.Read(head[:])
	_ = f.Close()
	buf := head[:n]

	if bytes.HasPrefix(buf, []byte("SQLite format 3\x00")) {
		db, err := openSQLiteReadOnly(src)
		if err != nil {
			return "", err
		}
		defer db.Close()
		rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type='table'`)
		if err != nil {
			return "", err
		}
		defer rows.Close()
		var hasPyPhrase, hasSun bool
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err == nil {
				if strings.HasPrefix(name, "py_phrase_") {
					hasPyPhrase = true
				}
				if name == "dict" || name == "userdict" {
					hasSun = true
				}
			}
		}
		if hasPyPhrase {
			return FormatIBus, nil
		}
		if hasSun {
			return FormatSunPinyin, nil
		}
		return "", errors.New("migrate: unrecognized SQLite userdb schema")
	}

	lower := strings.ToLower(filepath.Base(src))
	if strings.HasSuffix(lower, ".txt") || strings.Contains(lower, "userdb.txt") || bytes.HasPrefix(buf, []byte("# Rime")) || bytes.HasPrefix(buf, []byte("#@")) {
		return FormatRime, nil
	}
	if strings.HasSuffix(lower, ".mb") {
		return FormatFcitx, nil
	}
	// Heuristic: UTF-8 text with tab-separated columns vs binary fcitx.
	if bytes.IndexByte(buf, '\t') >= 0 && utf8.Valid(buf) {
		return FormatRime, nil
	}
	if len(buf) >= 9 {
		pyfaIdx := binary.LittleEndian.Uint32(buf[0:4])
		hzLen := int(buf[4])
		if pyfaIdx < uint32(len(fcitxPYFA)) && hzLen > 0 && 5+hzLen <= len(buf) && utf8.Valid(buf[5:5+hzLen]) {
			return FormatFcitx, nil
		}
	}
	return "", fmt.Errorf("migrate: could not detect format of %s", src)
}

// Migrate imports entries from src into the core/userdb directory outDir losslessly and idempotently.
func Migrate(opts Options) (*Report, error) {
	if opts.Src == "" {
		return nil, errors.New("migrate: -src is required")
	}
	if opts.Out == "" {
		return nil, errors.New("migrate: -out is required")
	}

	fm := opts.From
	if fm == "" || fm == FormatAuto {
		detected, err := DetectFormat(opts.Src)
		if err != nil {
			return nil, err
		}
		fm = detected
	}

	var parsed []core.UserEntry
	var err error
	switch fm {
	case FormatFcitx:
		parsed, err = ParseFcitxUserMB(opts.Src)
	case FormatSunPinyin:
		parsed, err = ParseSunPinyinUserDB(opts.Src)
	case FormatIBus:
		parsed, err = ParseIBusUserDB(opts.Src)
	case FormatRime:
		parsed, err = ParseRimeUserDB(opts.Src)
	default:
		return nil, fmt.Errorf("migrate: unsupported format %q", fm)
	}
	if err != nil {
		return nil, err
	}

	deduped := DeduplicateEntries(parsed)

	store, err := userdb.Open(opts.Out)
	if err != nil {
		return nil, err
	}
	defer store.Close()

	for _, e := range deduped {
		if err := store.UpsertEntry(e); err != nil {
			return nil, err
		}
	}
	if err := store.Compact(); err != nil {
		return nil, err
	}
	st := store.Stats()

	return &Report{
		DetectedFormat: fm,
		ParsedEntries:  len(parsed),
		UniqueEntries:  len(deduped),
		UserDBEntries:  st.EntryCount,
	}, nil
}

// DeduplicateEntries merges duplicate (SyllableKey, Text) entries by taking max(Freq) and max(LastUsed).
func DeduplicateEntries(entries []core.UserEntry) []core.UserEntry {
	type key struct {
		syll string
		text string
	}
	idxMap := make(map[key]int, len(entries))
	out := make([]core.UserEntry, 0, len(entries))
	for _, e := range entries {
		sk := normalizePinyinList(e.SyllableKey)
		if sk == "" || e.Text == "" {
			continue
		}
		e.SyllableKey = sk
		if e.Freq == 0 {
			e.Freq = 1
		}
		e.IsPhrase = e.IsPhrase || utf8.RuneCountInString(e.Text) > 1
		k := key{syll: sk, text: e.Text}
		if idx, ok := idxMap[k]; ok {
			if e.Freq > out[idx].Freq {
				out[idx].Freq = e.Freq
			}
			if e.LastUsed > out[idx].LastUsed {
				out[idx].LastUsed = e.LastUsed
			}
			out[idx].IsPhrase = out[idx].IsPhrase || e.IsPhrase
			continue
		}
		idxMap[k] = len(out)
		out = append(out, e)
	}
	return out
}

// ParseFcitxUserMB parses Fcitx 4 pyusrphrase.mb strictly read-only.
func ParseFcitxUserMB(path string) ([]core.UserEntry, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, nil
	}

	off := 0
	var out []core.UserEntry
	for off < len(data) {
		if off+5 > len(data) {
			return nil, fmt.Errorf("fcitx pyusrphrase.mb truncated at offset %d", off)
		}
		pyfaIdx := int(binary.LittleEndian.Uint32(data[off : off+4]))
		off += 4
		if pyfaIdx < 0 || pyfaIdx >= len(fcitxPYFA) {
			return nil, fmt.Errorf("fcitx pyusrphrase.mb invalid pyfaIdx %d", pyfaIdx)
		}
		firstSyll := fcitxPYFA[pyfaIdx]
		hzLen := int(data[off])
		off++
		if off+hzLen+4 > len(data) {
			return nil, fmt.Errorf("fcitx pyusrphrase.mb truncated hz at offset %d", off)
		}
		hz := string(data[off : off+hzLen])
		off += hzLen
		cnt := int(binary.LittleEndian.Uint32(data[off : off+4]))
		off += 4
		for j := 0; j < cnt; j++ {
			if off+4 > len(data) {
				return nil, fmt.Errorf("fcitx pyusrphrase.mb truncated mapLen at offset %d", off)
			}
			mapLen := int(binary.LittleEndian.Uint32(data[off : off+4]))
			off += 4
			if off+mapLen+4 > len(data) {
				return nil, fmt.Errorf("fcitx pyusrphrase.mb truncated map at offset %d", off)
			}
			mapStr := string(data[off : off+mapLen])
			off += mapLen
			plen := int(binary.LittleEndian.Uint32(data[off : off+4]))
			off += 4
			if off+plen+8 > len(data) {
				return nil, fmt.Errorf("fcitx pyusrphrase.mb truncated phrase at offset %d", off)
			}
			ph := string(data[off : off+plen])
			off += plen
			_ = binary.LittleEndian.Uint32(data[off : off+4]) // idx
			off += 4
			hit := binary.LittleEndian.Uint32(data[off : off+4])
			off += 4

			if mapLen%2 != 0 {
				continue
			}
			sylls := make([]string, 1+mapLen/2)
			sylls[0] = firstSyll
			valid := true
			for k := 0; k < mapLen; k += 2 {
				sy, ok := fcitxCodeToSyllable(mapStr[k : k+2])
				if !ok {
					valid = false
					break
				}
				sylls[1+k/2] = sy
			}
			full := hz + ph
			if !valid || full == "" || !utf8.ValidString(full) {
				continue
			}
			freq := hit
			if freq == 0 {
				freq = 1
			}
			out = append(out, core.UserEntry{
				Text:        full,
				SyllableKey: strings.Join(sylls, " "),
				Freq:        freq,
				IsPhrase:    utf8.RuneCountInString(full) > 1,
			})
		}
	}
	return out, nil
}

// ParseSunPinyinUserDB parses SunPinyin SQLite userdict (dict or userdict table) read-only.
func ParseSunPinyinUserDB(path string) ([]core.UserEntry, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	db, err := openSQLiteReadOnly(path)
	if err != nil {
		return nil, err
	}
	defer db.Close()

	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type='table'`)
	if err != nil {
		return nil, err
	}
	tables := make(map[string]bool)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err == nil {
			tables[name] = true
		}
	}
	rows.Close()

	var out []core.UserEntry
	if tables["dict"] {
		q := `SELECT len, i0, f0, i1, f1, i2, f2, i3, f3, i4, f4, i5, f5, utf8str FROM dict`
		r, err := db.Query(q)
		if err != nil {
			return nil, err
		}
		defer r.Close()
		for r.Next() {
			var length int
			var ini [6]int
			var fin [6]int
			var text string
			if err := r.Scan(&length, &ini[0], &fin[0], &ini[1], &fin[1], &ini[2], &fin[2],
				&ini[3], &fin[3], &ini[4], &fin[4], &ini[5], &fin[5], &text); err != nil {
				return nil, err
			}
			if length <= 0 || length > 6 || text == "" || !utf8.ValidString(text) {
				continue
			}
			sylls := make([]string, 0, length)
			valid := true
			for k := 0; k < length; k++ {
				if ini[k] < 0 || ini[k] >= len(sunInitials) || fin[k] < 0 || fin[k] >= len(sunFinals) {
					valid = false
					break
				}
				sy := dict.NormalizeSyllable(sunInitials[ini[k]] + sunFinals[fin[k]])
				if sy == "" {
					valid = false
					break
				}
				sylls = append(sylls, sy)
			}
			if !valid {
				continue
			}
			out = append(out, core.UserEntry{
				Text:        text,
				SyllableKey: strings.Join(sylls, " "),
				Freq:        1,
				IsPhrase:    utf8.RuneCountInString(text) > 1,
			})
		}
		if err := r.Err(); err != nil {
			return nil, err
		}
		return out, nil
	}

	if tables["userdict"] {
		// Generic userdict(phrase/utf8str, pinyin/syllables, freq/count) fallback.
		colsRows, err := db.Query(`PRAGMA table_info(userdict)`)
		if err != nil {
			return nil, err
		}
		cols := make(map[string]bool)
		for colsRows.Next() {
			var cid int
			var name, ctype string
			var notnull int
			var dflt sql.NullString
			var pk int
			if err := colsRows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err == nil {
				cols[strings.ToLower(name)] = true
			}
		}
		colsRows.Close()

		textCol := pickCol(cols, "utf8str", "phrase", "word", "text")
		syllCol := pickCol(cols, "pinyin", "syllables", "syllable_key", "key")
		freqCol := pickCol(cols, "freq", "count", "hit")
		if textCol == "" || syllCol == "" {
			return nil, fmt.Errorf("sunpinyin userdict missing expected text/pinyin columns")
		}
		selectFreq := "1"
		if freqCol != "" {
			selectFreq = freqCol
		}
		r, err := db.Query(fmt.Sprintf("SELECT %s, %s, %s FROM userdict", textCol, syllCol, selectFreq))
		if err != nil {
			return nil, err
		}
		defer r.Close()
		for r.Next() {
			var text, syll string
			var freq int64
			if err := r.Scan(&text, &syll, &freq); err != nil {
				return nil, err
			}
			sk := normalizePinyinList(syll)
			if sk == "" || text == "" {
				continue
			}
			if freq <= 0 {
				freq = 1
			}
			out = append(out, core.UserEntry{
				Text:        text,
				SyllableKey: sk,
				Freq:        uint32(freq),
				IsPhrase:    utf8.RuneCountInString(text) > 1,
			})
		}
		return out, r.Err()
	}

	return nil, errors.New("migrate: sunpinyin DB contains neither dict nor userdict table")
}

func pickCol(cols map[string]bool, candidates ...string) string {
	for _, c := range candidates {
		if cols[c] {
			return c
		}
	}
	return ""
}

// ParseIBusUserDB parses IBus-Pinyin SQLite user.db (py_phrase_0..15) strictly read-only.
func ParseIBusUserDB(path string) ([]core.UserEntry, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	db, err := openSQLiteReadOnly(path)
	if err != nil {
		return nil, err
	}
	defer db.Close()

	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type='table' AND name LIKE 'py_phrase_%'`)
	if err != nil {
		return nil, err
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err == nil {
			tables = append(tables, name)
		}
	}
	rows.Close()

	var out []core.UserEntry
	for _, tbl := range tables {
		var idx int
		if _, err := fmt.Sscanf(tbl, "py_phrase_%d", &idx); err != nil {
			continue
		}
		syllCount := idx + 1
		if syllCount <= 0 || syllCount > 16 {
			continue
		}
		var cols strings.Builder
		cols.WriteString("phrase, freq")
		for i := 0; i < syllCount; i++ {
			fmt.Fprintf(&cols, ", s%d, y%d", i, i)
		}
		trows, err := db.Query(fmt.Sprintf("SELECT %s FROM %s", cols.String(), tbl))
		if err != nil {
			return nil, err
		}

		var phrase string
		var freq int64
		sy := make([]int, 2*syllCount)
		targets := make([]any, 2+len(sy))
		targets[0] = &phrase
		targets[1] = &freq
		for i := range sy {
			targets[2+i] = &sy[i]
		}
		for trows.Next() {
			if err := trows.Scan(targets...); err != nil {
				trows.Close()
				return nil, err
			}
			if phrase == "" || !utf8.ValidString(phrase) {
				continue
			}
			sylls := make([]string, syllCount)
			valid := true
			for i := 0; i < syllCount; i++ {
				py, ok := pyzySyllable(sy[2*i], sy[2*i+1])
				if !ok {
					valid = false
					break
				}
				sylls[i] = py
			}
			if !valid {
				continue
			}
			f := uint32(1)
			if freq > 0 {
				f = uint32(freq)
			}
			out = append(out, core.UserEntry{
				Text:        phrase,
				SyllableKey: strings.Join(sylls, " "),
				Freq:        f,
				IsPhrase:    utf8.RuneCountInString(phrase) > 1,
			})
		}
		trows.Close()
		if err := trows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// ParseRimeUserDB parses Rime *.userdb.txt TSV files strictly read-only.
// Format: <space-separated-key>\t<phrase>\t<c=... d=... t=...>
func ParseRimeUserDB(path string) ([]core.UserEntry, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var out []core.UserEntry
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r\n")
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) < 2 {
			continue
		}
		sk := normalizePinyinList(parts[0])
		text := strings.TrimSpace(parts[1])
		if sk == "" || text == "" || !utf8.ValidString(text) {
			continue
		}

		var commits int64 = 1
		var hasCommits bool
		var dee float64
		var tick int64
		if len(parts) >= 3 {
			for _, tok := range strings.Fields(parts[2]) {
				if strings.HasPrefix(tok, "c=") {
					if v, err := strconv.ParseInt(tok[2:], 10, 64); err == nil {
						commits = v
						hasCommits = true
					}
				} else if strings.HasPrefix(tok, "d=") {
					if v, err := strconv.ParseFloat(tok[2:], 64); err == nil {
						dee = v
					}
				} else if strings.HasPrefix(tok, "t=") {
					if v, err := strconv.ParseInt(tok[2:], 10, 64); err == nil {
						tick = v
					}
				}
			}
		}
		// In Rime userdb, c <= 0 indicates a deleted/tombstoned entry.
		if hasCommits && commits <= 0 {
			continue
		}
		var freq uint32 = 1
		if hasCommits {
			freq = uint32(commits)
		} else if dee > 0 {
			freq = uint32(math.Max(1, math.Round(dee)))
		}
		out = append(out, core.UserEntry{
			Text:        text,
			SyllableKey: sk,
			Freq:        freq,
			LastUsed:    tick,
			IsPhrase:    utf8.RuneCountInString(text) > 1,
		})
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func normalizePinyinList(raw string) string {
	fields := strings.Fields(strings.TrimSpace(raw))
	if len(fields) == 0 {
		return ""
	}
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		f = strings.TrimRight(f, "012345")
		ns := dict.NormalizeSyllable(f)
		if ns != "" {
			out = append(out, ns)
		}
	}
	return strings.Join(out, " ")
}
