package shuangpin

import "strings"

type canonicalSyllable struct {
	Syllable string
	Initial  string
	Final    string
	ZeroInit bool
}

// canonicalSyllables enumerates all standard Mandarin Pinyin syllables
// using canonical v/u and ve/ue normalization:
// - nv, lv, nve, lve use 'v' / 've'
// - ju, qu, xu, yu, jue, que, xue, yue use 'u' / 'ue'
var canonicalSyllables = []canonicalSyllable{
	// Zero-initial syllables
	{"a", "", "a", true},
	{"ai", "", "ai", true},
	{"an", "", "an", true},
	{"ang", "", "ang", true},
	{"ao", "", "ao", true},
	{"e", "", "e", true},
	{"ei", "", "ei", true},
	{"en", "", "en", true},
	{"eng", "", "eng", true},
	{"er", "", "er", true},
	{"ng", "", "ng", true},
	{"o", "", "o", true},
	{"ou", "", "ou", true},

	// b
	{"ba", "b", "a", false},
	{"bai", "b", "ai", false},
	{"ban", "b", "an", false},
	{"bang", "b", "ang", false},
	{"bao", "b", "ao", false},
	{"bei", "b", "ei", false},
	{"ben", "b", "en", false},
	{"beng", "b", "eng", false},
	{"bi", "b", "i", false},
	{"bian", "b", "ian", false},
	{"biao", "b", "iao", false},
	{"bie", "b", "ie", false},
	{"bin", "b", "in", false},
	{"bing", "b", "ing", false},
	{"bo", "b", "o", false},
	{"bu", "b", "u", false},

	// p
	{"pa", "p", "a", false},
	{"pai", "p", "ai", false},
	{"pan", "p", "an", false},
	{"pang", "p", "ang", false},
	{"pao", "p", "ao", false},
	{"pei", "p", "ei", false},
	{"pen", "p", "en", false},
	{"peng", "p", "eng", false},
	{"pi", "p", "i", false},
	{"pian", "p", "ian", false},
	{"piao", "p", "iao", false},
	{"pie", "p", "ie", false},
	{"pin", "p", "in", false},
	{"ping", "p", "ing", false},
	{"po", "p", "o", false},
	{"pou", "p", "ou", false},
	{"pu", "p", "u", false},

	// m
	{"m", "m", "", false},
	{"ma", "m", "a", false},
	{"mai", "m", "ai", false},
	{"man", "m", "an", false},
	{"mang", "m", "ang", false},
	{"mao", "m", "ao", false},
	{"me", "m", "e", false},
	{"mei", "m", "ei", false},
	{"men", "m", "en", false},
	{"meng", "m", "eng", false},
	{"mi", "m", "i", false},
	{"mian", "m", "ian", false},
	{"miao", "m", "iao", false},
	{"mie", "m", "ie", false},
	{"min", "m", "in", false},
	{"ming", "m", "ing", false},
	{"miu", "m", "iu", false},
	{"mo", "m", "o", false},
	{"mou", "m", "ou", false},
	{"mu", "m", "u", false},

	// f
	{"fa", "f", "a", false},
	{"fan", "f", "an", false},
	{"fang", "f", "ang", false},
	{"fei", "f", "ei", false},
	{"fen", "f", "en", false},
	{"feng", "f", "eng", false},
	{"fiao", "f", "iao", false},
	{"fo", "f", "o", false},
	{"fou", "f", "ou", false},
	{"fu", "f", "u", false},

	// d
	{"da", "d", "a", false},
	{"dai", "d", "ai", false},
	{"dan", "d", "an", false},
	{"dang", "d", "ang", false},
	{"dao", "d", "ao", false},
	{"de", "d", "e", false},
	{"dei", "d", "ei", false},
	{"den", "d", "en", false},
	{"deng", "d", "eng", false},
	{"di", "d", "i", false},
	{"dia", "d", "ia", false},
	{"dian", "d", "ian", false},
	{"diao", "d", "iao", false},
	{"die", "d", "ie", false},
	{"ding", "d", "ing", false},
	{"diu", "d", "iu", false},
	{"dong", "d", "ong", false},
	{"dou", "d", "ou", false},
	{"du", "d", "u", false},
	{"duan", "d", "uan", false},
	{"dui", "d", "ui", false},
	{"dun", "d", "un", false},
	{"duo", "d", "uo", false},

	// t
	{"ta", "t", "a", false},
	{"tai", "t", "ai", false},
	{"tan", "t", "an", false},
	{"tang", "t", "ang", false},
	{"tao", "t", "ao", false},
	{"te", "t", "e", false},
	{"tei", "t", "ei", false},
	{"teng", "t", "eng", false},
	{"ti", "t", "i", false},
	{"tian", "t", "ian", false},
	{"tiao", "t", "iao", false},
	{"tie", "t", "ie", false},
	{"ting", "t", "ing", false},
	{"tong", "t", "ong", false},
	{"tou", "t", "ou", false},
	{"tu", "t", "u", false},
	{"tuan", "t", "uan", false},
	{"tui", "t", "ui", false},
	{"tun", "t", "un", false},
	{"tuo", "t", "uo", false},

	// n
	{"n", "n", "", false},
	{"na", "n", "a", false},
	{"nai", "n", "ai", false},
	{"nan", "n", "an", false},
	{"nang", "n", "ang", false},
	{"nao", "n", "ao", false},
	{"ne", "n", "e", false},
	{"nei", "n", "ei", false},
	{"nen", "n", "en", false},
	{"neng", "n", "eng", false},
	{"ni", "n", "i", false},
	{"nian", "n", "ian", false},
	{"niang", "n", "iang", false},
	{"niao", "n", "iao", false},
	{"nie", "n", "ie", false},
	{"nin", "n", "in", false},
	{"ning", "n", "ing", false},
	{"niu", "n", "iu", false},
	{"nong", "n", "ong", false},
	{"nou", "n", "ou", false},
	{"nu", "n", "u", false},
	{"nuan", "n", "uan", false},
	{"nuo", "n", "uo", false},
	{"nv", "n", "v", false},
	{"nve", "n", "ve", false},

	// l
	{"la", "l", "a", false},
	{"lai", "l", "ai", false},
	{"lan", "l", "an", false},
	{"lang", "l", "ang", false},
	{"lao", "l", "ao", false},
	{"le", "l", "e", false},
	{"lei", "l", "ei", false},
	{"leng", "l", "eng", false},
	{"li", "l", "i", false},
	{"lia", "l", "ia", false},
	{"lian", "l", "ian", false},
	{"liang", "l", "iang", false},
	{"liao", "l", "iao", false},
	{"lie", "l", "ie", false},
	{"lin", "l", "in", false},
	{"ling", "l", "ing", false},
	{"liu", "l", "iu", false},
	{"lo", "l", "o", false},
	{"long", "l", "ong", false},
	{"lou", "l", "ou", false},
	{"lu", "l", "u", false},
	{"luan", "l", "uan", false},
	{"lun", "l", "un", false},
	{"luo", "l", "uo", false},
	{"lv", "l", "v", false},
	{"lve", "l", "ve", false},

	// g
	{"ga", "g", "a", false},
	{"gai", "g", "ai", false},
	{"gan", "g", "an", false},
	{"gang", "g", "ang", false},
	{"gao", "g", "ao", false},
	{"ge", "g", "e", false},
	{"gei", "g", "ei", false},
	{"gen", "g", "en", false},
	{"geng", "g", "eng", false},
	{"gong", "g", "ong", false},
	{"gou", "g", "ou", false},
	{"gu", "g", "u", false},
	{"gua", "g", "ua", false},
	{"guai", "g", "uai", false},
	{"guan", "g", "uan", false},
	{"guang", "g", "uang", false},
	{"gui", "g", "ui", false},
	{"gun", "g", "un", false},
	{"guo", "g", "uo", false},

	// k
	{"ka", "k", "a", false},
	{"kai", "k", "ai", false},
	{"kan", "k", "an", false},
	{"kang", "k", "ang", false},
	{"kao", "k", "ao", false},
	{"ke", "k", "e", false},
	{"kei", "k", "ei", false},
	{"ken", "k", "en", false},
	{"keng", "k", "eng", false},
	{"kong", "k", "ong", false},
	{"kou", "k", "ou", false},
	{"ku", "k", "u", false},
	{"kua", "k", "ua", false},
	{"kuai", "k", "uai", false},
	{"kuan", "k", "uan", false},
	{"kuang", "k", "uang", false},
	{"kui", "k", "ui", false},
	{"kun", "k", "un", false},
	{"kuo", "k", "uo", false},

	// h
	{"ha", "h", "a", false},
	{"hai", "h", "ai", false},
	{"han", "h", "an", false},
	{"hang", "h", "ang", false},
	{"hao", "h", "ao", false},
	{"he", "h", "e", false},
	{"hei", "h", "ei", false},
	{"hen", "h", "en", false},
	{"heng", "h", "eng", false},
	{"hm", "h", "m", false},
	{"hng", "h", "ng", false},
	{"hong", "h", "ong", false},
	{"hou", "h", "ou", false},
	{"hu", "h", "u", false},
	{"hua", "h", "ua", false},
	{"huai", "h", "uai", false},
	{"huan", "h", "uan", false},
	{"huang", "h", "uang", false},
	{"hui", "h", "ui", false},
	{"hun", "h", "un", false},
	{"huo", "h", "uo", false},

	// j
	{"ji", "j", "i", false},
	{"jia", "j", "ia", false},
	{"jian", "j", "ian", false},
	{"jiang", "j", "iang", false},
	{"jiao", "j", "iao", false},
	{"jie", "j", "ie", false},
	{"jin", "j", "in", false},
	{"jing", "j", "ing", false},
	{"jiong", "j", "iong", false},
	{"jiu", "j", "iu", false},
	{"ju", "j", "u", false},
	{"juan", "j", "uan", false},
	{"jue", "j", "ue", false},
	{"jun", "j", "un", false},

	// q
	{"qi", "q", "i", false},
	{"qia", "q", "ia", false},
	{"qian", "q", "ian", false},
	{"qiang", "q", "iang", false},
	{"qiao", "q", "iao", false},
	{"qie", "q", "ie", false},
	{"qin", "q", "in", false},
	{"qing", "q", "ing", false},
	{"qiong", "q", "iong", false},
	{"qiu", "q", "iu", false},
	{"qu", "q", "u", false},
	{"quan", "q", "uan", false},
	{"que", "q", "ue", false},
	{"qun", "q", "un", false},

	// x
	{"xi", "x", "i", false},
	{"xia", "x", "ia", false},
	{"xian", "x", "ian", false},
	{"xiang", "x", "iang", false},
	{"xiao", "x", "iao", false},
	{"xie", "x", "ie", false},
	{"xin", "x", "in", false},
	{"xing", "x", "ing", false},
	{"xiong", "x", "iong", false},
	{"xiu", "x", "iu", false},
	{"xu", "x", "u", false},
	{"xuan", "x", "uan", false},
	{"xue", "x", "ue", false},
	{"xun", "x", "un", false},

	// zh
	{"zha", "zh", "a", false},
	{"zhai", "zh", "ai", false},
	{"zhan", "zh", "an", false},
	{"zhang", "zh", "ang", false},
	{"zhao", "zh", "ao", false},
	{"zhe", "zh", "e", false},
	{"zhei", "zh", "ei", false},
	{"zhen", "zh", "en", false},
	{"zheng", "zh", "eng", false},
	{"zhi", "zh", "i", false},
	{"zhong", "zh", "ong", false},
	{"zhou", "zh", "ou", false},
	{"zhu", "zh", "u", false},
	{"zhua", "zh", "ua", false},
	{"zhuai", "zh", "uai", false},
	{"zhuan", "zh", "uan", false},
	{"zhuang", "zh", "uang", false},
	{"zhui", "zh", "ui", false},
	{"zhun", "zh", "un", false},
	{"zhuo", "zh", "uo", false},

	// ch
	{"cha", "ch", "a", false},
	{"chai", "ch", "ai", false},
	{"chan", "ch", "an", false},
	{"chang", "ch", "ang", false},
	{"chao", "ch", "ao", false},
	{"che", "ch", "e", false},
	{"chen", "ch", "en", false},
	{"cheng", "ch", "eng", false},
	{"chi", "ch", "i", false},
	{"chong", "ch", "ong", false},
	{"chou", "ch", "ou", false},
	{"chu", "ch", "u", false},
	{"chua", "ch", "ua", false},
	{"chuai", "ch", "uai", false},
	{"chuan", "ch", "uan", false},
	{"chuang", "ch", "uang", false},
	{"chui", "ch", "ui", false},
	{"chun", "ch", "un", false},
	{"chuo", "ch", "uo", false},

	// sh
	{"sha", "sh", "a", false},
	{"shai", "sh", "ai", false},
	{"shan", "sh", "an", false},
	{"shang", "sh", "ang", false},
	{"shao", "sh", "ao", false},
	{"she", "sh", "e", false},
	{"shei", "sh", "ei", false},
	{"shen", "sh", "en", false},
	{"sheng", "sh", "eng", false},
	{"shi", "sh", "i", false},
	{"shou", "sh", "ou", false},
	{"shu", "sh", "u", false},
	{"shua", "sh", "ua", false},
	{"shuai", "sh", "uai", false},
	{"shuan", "sh", "uan", false},
	{"shuang", "sh", "uang", false},
	{"shui", "sh", "ui", false},
	{"shun", "sh", "un", false},
	{"shuo", "sh", "uo", false},

	// r
	{"ran", "r", "an", false},
	{"rang", "r", "ang", false},
	{"rao", "r", "ao", false},
	{"re", "r", "e", false},
	{"ren", "r", "en", false},
	{"reng", "r", "eng", false},
	{"ri", "r", "i", false},
	{"rong", "r", "ong", false},
	{"rou", "r", "ou", false},
	{"ru", "r", "u", false},
	{"rua", "r", "ua", false},
	{"ruan", "r", "uan", false},
	{"rui", "r", "ui", false},
	{"run", "r", "un", false},
	{"ruo", "r", "uo", false},

	// z
	{"za", "z", "a", false},
	{"zai", "z", "ai", false},
	{"zan", "z", "an", false},
	{"zang", "z", "ang", false},
	{"zao", "z", "ao", false},
	{"ze", "z", "e", false},
	{"zei", "z", "ei", false},
	{"zen", "z", "en", false},
	{"zeng", "z", "eng", false},
	{"zi", "z", "i", false},
	{"zong", "z", "ong", false},
	{"zou", "z", "ou", false},
	{"zu", "z", "u", false},
	{"zuan", "z", "uan", false},
	{"zui", "z", "ui", false},
	{"zun", "z", "un", false},
	{"zuo", "z", "uo", false},

	// c
	{"ca", "c", "a", false},
	{"cai", "c", "ai", false},
	{"can", "c", "an", false},
	{"cang", "c", "ang", false},
	{"cao", "c", "ao", false},
	{"ce", "c", "e", false},
	{"cen", "c", "en", false},
	{"ceng", "c", "eng", false},
	{"ci", "c", "i", false},
	{"cong", "c", "ong", false},
	{"cou", "c", "ou", false},
	{"cu", "c", "u", false},
	{"cuan", "c", "uan", false},
	{"cui", "c", "ui", false},
	{"cun", "c", "un", false},
	{"cuo", "c", "uo", false},

	// s
	{"sa", "s", "a", false},
	{"sai", "s", "ai", false},
	{"san", "s", "an", false},
	{"sang", "s", "ang", false},
	{"sao", "s", "ao", false},
	{"se", "s", "e", false},
	{"sen", "s", "en", false},
	{"seng", "s", "eng", false},
	{"si", "s", "i", false},
	{"song", "s", "ong", false},
	{"sou", "s", "ou", false},
	{"su", "s", "u", false},
	{"suan", "s", "uan", false},
	{"sui", "s", "ui", false},
	{"sun", "s", "un", false},
	{"suo", "s", "uo", false},

	// y
	{"ya", "y", "a", false},
	{"yan", "y", "an", false},
	{"yang", "y", "ang", false},
	{"yao", "y", "ao", false},
	{"ye", "y", "e", false},
	{"yi", "y", "i", false},
	{"yin", "y", "in", false},
	{"ying", "y", "ing", false},
	{"yo", "y", "o", false},
	{"yong", "y", "ong", false},
	{"you", "y", "ou", false},
	{"yu", "y", "u", false},
	{"yuan", "y", "uan", false},
	{"yue", "y", "ue", false},
	{"yun", "y", "un", false},

	// w
	{"wa", "w", "a", false},
	{"wai", "w", "ai", false},
	{"wan", "w", "an", false},
	{"wang", "w", "ang", false},
	{"wei", "w", "ei", false},
	{"wen", "w", "en", false},
	{"weng", "w", "eng", false},
	{"wo", "w", "o", false},
	{"wu", "w", "u", false},
}

var (
	canonicalByInitFinal map[string]canonicalSyllable
	canonicalBySyll      map[string]canonicalSyllable
	initialIndexMap      map[string]uint8
	finalIndexMap        map[string]uint8
)

var allInitials = []string{
	"", "b", "p", "m", "f", "d", "t", "n", "l",
	"g", "k", "h", "j", "q", "x", "zh", "ch", "sh",
	"r", "z", "c", "s", "y", "w",
}

var allFinals = []string{
	"a", "ai", "an", "ang", "ao",
	"e", "ei", "en", "eng", "er",
	"i", "ia", "ian", "iang", "iao", "ie", "in", "ing", "iong", "iu",
	"o", "ong", "ou",
	"u", "ua", "uai", "uan", "uang", "ue", "ui", "un", "uo",
	"v", "ve",
	"m", "ng", "",
}

func init() {
	canonicalByInitFinal = make(map[string]canonicalSyllable, len(canonicalSyllables))
	canonicalBySyll = make(map[string]canonicalSyllable, len(canonicalSyllables))
	for _, cs := range canonicalSyllables {
		canonicalBySyll[cs.Syllable] = cs
		canonicalByInitFinal[cs.Initial+"\x00"+cs.Final] = cs
	}
	initialIndexMap = make(map[string]uint8, len(allInitials))
	for i, ini := range allInitials {
		initialIndexMap[ini] = uint8(i)
	}
	finalIndexMap = make(map[string]uint8, len(allFinals))
	for i, fin := range allFinals {
		finalIndexMap[fin] = uint8(i)
	}
}

// CanonicalizePair normalizes (initial, final) according to canonical Mandarin rules:
// - l/n + ue -> lve / nve
// - j/q/x/y + v -> ju / qu / xu / yu
// - j/q/x/y + ve -> jue / que / xue / yue
func CanonicalizePair(initial, final string) (string, bool) {
	switch initial {
	case "l", "n":
		if final == "ue" {
			final = "ve"
		}
	case "j", "q", "x", "y":
		if final == "v" {
			final = "u"
		} else if final == "ve" {
			final = "ue"
		}
	}
	cs, ok := canonicalByInitFinal[initial+"\x00"+final]
	if !ok {
		return "", false
	}
	return cs.Syllable, true
}

// CanonicalizeSyllable normalizes a full pinyin string (e.g. "jv" -> "ju", "lue" -> "lve").
func CanonicalizeSyllable(syll string) string {
	s := strings.ToLower(strings.TrimSpace(syll))
	switch s {
	case "lue":
		return "lve"
	case "nue":
		return "nve"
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
	case "nü":
		return "nv"
	case "lü":
		return "lv"
	case "nüe":
		return "nve"
	case "lüe":
		return "lve"
	default:
		return s
	}
}
