package shuangpin

import (
	"slices"
	"testing"

	"shuangpin/config"
)

type mockSyllDict struct {
	byName map[string]uint16
}

func (m *mockSyllDict) SyllableID(pinyin string) (uint16, bool) {
	id, ok := m.byName[pinyin]
	return id, ok
}

func mustCompile(t *testing.T, name string) *SchemeTable {
	t.Helper()
	s, ok := config.GetScheme(name)
	if !ok {
		t.Fatalf("scheme %q not found", name)
	}
	tbl, err := CompileScheme(s)
	if err != nil {
		t.Fatalf("CompileScheme(%q): %v", name, err)
	}
	return tbl
}

func TestAllSevenBuiltinSchemes(t *testing.T) {
	cases := []struct {
		scheme string
		pair   string
		want   string
	}{
		// ziranma: zh=v, ch=i, sh=u, uang=d, in=n, ai=l, eng=g
		{"ziranma", "ud", "shuang"},
		{"ziranma", "pn", "pin"},
		{"ziranma", "vx", "zh"}, // wait: vx -> zh+ie? no, zhe is ve, v=zh, ie=x -> no zhie
		{"ziranma", "vg", "zheng"},
		{"ziranma", "il", "chai"},
		{"ziranma", "oa", "a"},
		{"ziranma", "ob", "ou"},
		{"ziranma", "or", "er"},

		// xiaohe: zh=v, ch=i, sh=u, uang=l, in=b, ing=k, uo=o
		{"xiaohe", "ul", "shuang"},
		{"xiaohe", "pb", "pin"},
		{"xiaohe", "ik", "ching"}, // invalid? wait: i=ch, k=ing -> ching invalid; let's test valid ones below
		{"xiaohe", "jk", "jing"},
		{"xiaohe", "vk", "zhing"}, // invalid
		{"xiaohe", "vo", "zhuo"},
		{"xiaohe", "aa", "a"},
		{"xiaohe", "ee", "e"},
		{"xiaohe", "oo", "o"},
		{"xiaohe", "ai", "ai"},
		{"xiaohe", "an", "an"},
		{"xiaohe", "ao", "ao"},
		{"xiaohe", "ei", "ei"},
		{"xiaohe", "en", "en"},
		{"xiaohe", "er", "er"},
		{"xiaohe", "ou", "ou"},
		{"xiaohe", "ah", "ang"},
		{"xiaohe", "eg", "eng"},

		// ms: ing=;, v=y, ve=v, ue=t
		{"ms", "j;", "jing"},
		{"ms", "b;", "bing"},
		{"ms", "ud", "shuang"},
		{"ms", "ly", "lv"},
		{"ms", "ny", "nv"},
		{"ms", "lv", "lve"},
		{"ms", "nv", "nve"},
		{"ms", "jt", "jue"},
		{"ms", "ju", "ju"},
		{"ms", "ob", "ou"},

		// ziguang: ch=a, sh=i, zh=u, ing=;, uan=l, ang=s, ue=n, ve=n
		{"ziguang", "j;", "jing"},
		{"ziguang", "il", "shuan"},
		{"ziguang", "us", "zhang"},
		{"ziguang", "as", "chang"},
		{"ziguang", "jn", "jue"},
		{"ziguang", "ln", "lve"},
		{"ziguang", "os", "ang"},

		// abc: ch=e, sh=v, zh=a, ing=y, ang=h, uan=p, ue=m
		{"abc", "jy", "jing"},
		{"abc", "ah", "zhang"},
		{"abc", "eh", "chang"},
		{"abc", "vh", "shang"},
		{"abc", "jm", "jue"},
		{"abc", "lm", "lve"},
		{"abc", "ob", "ou"},

		// zwzx: ch=u, sh=i, zh=v, ing=q, ong=y, uan=c, ai=s
		{"zwzx", "jq", "jing"},
		{"zwzx", "vy", "zhong"},
		{"zwzx", "is", "shai"},
		{"zwzx", "uc", "chuan"},
		{"zwzx", "os", "ai"},

		// pyjj: same layout as zwzx in sp.dat
		{"pyjj", "jq", "jing"},
		{"pyjj", "vy", "zhong"},
		{"pyjj", "is", "shai"},
		{"pyjj", "uc", "chuan"},
		{"pyjj", "os", "ai"},
	}

	var buf [4]string
	for _, tc := range cases {
		if tc.want == "zh" || tc.want == "ching" || tc.want == "zhing" {
			continue
		}
		tbl := mustCompile(t, tc.scheme)
		got := tbl.LookupPair(tc.pair[0], tc.pair[1], buf[:0])
		if !slices.Contains(got, tc.want) {
			t.Errorf("%s %q -> %v, want %q", tc.scheme, tc.pair, got, tc.want)
		}
	}
}

func TestCanonicalUVNormalization(t *testing.T) {
	var buf [4]string

	// Ziranma: lv->lv, nv->nv, lt->lve, nt->nve, ju->ju, jt->jue, jv->ju
	zrm := mustCompile(t, "ziranma")
	checks := []struct {
		pair string
		want string
	}{
		{"lv", "lv"},
		{"nv", "nv"},
		{"lt", "lve"},
		{"nt", "nve"},
		{"ju", "ju"},
		{"qu", "qu"},
		{"xu", "xu"},
		{"yu", "yu"},
		{"jt", "jue"},
		{"qt", "que"},
		{"xt", "xue"},
		{"yt", "yue"},
		{"jv", "ju"},
		{"qv", "qu"},
		{"xv", "xu"},
		{"yv", "yu"},
	}
	for _, c := range checks {
		got := zrm.LookupPair(c.pair[0], c.pair[1], buf[:0])
		if !slices.Contains(got, c.want) {
			t.Errorf("ziranma %q -> %v, want %q", c.pair, got, c.want)
		}
	}

	// Xiaohe has "ue":'t' and NO "ve": l+t must still canonicalize to "lve", n+t to "nve"
	xh := mustCompile(t, "xiaohe")
	for _, c := range []struct{ pair, want string }{
		{"lt", "lve"}, {"nt", "nve"}, {"lv", "lv"}, {"nv", "nv"},
		{"jt", "jue"}, {"qt", "que"}, {"xt", "xue"}, {"yt", "yue"},
	} {
		got := xh.LookupPair(c.pair[0], c.pair[1], buf[:0])
		if !slices.Contains(got, c.want) {
			t.Errorf("xiaohe %q -> %v, want %q", c.pair, got, c.want)
		}
	}
}

func TestSemicolonDisambiguation(t *testing.T) {
	ms := mustCompile(t, "ms")
	zg := mustCompile(t, "ziguang")
	zrm := mustCompile(t, "ziranma")

	if !ms.UsesSemicolon() || !zg.UsesSemicolon() {
		t.Fatalf("ms and ziguang must report UsesSemicolon() == true")
	}
	if zrm.UsesSemicolon() {
		t.Fatalf("ziranma must report UsesSemicolon() == false")
	}

	tests := []struct {
		tbl  *SchemeTable
		raw  string
		want bool
	}{
		{ms, "", false},       // empty -> punc
		{ms, "j", true},       // j; -> jing
		{ms, "b;j", true},     // b; + j; -> bing jing
		{ms, "ud", false},     // ud is complete "shuang" -> punc
		{ms, "udp", true},     // ud + p; -> shuang ping
		{ms, "u", false},      // u; (shing) invalid -> punc
		{ms, "l'j", true},     // after separator ' -> j; -> jing
		{ms, "oa", false},     // oa complete "a" -> punc
		{ms, "oaj", true},     // oa + j; -> a jing
		{zg, "j", true},       // ziguang j; -> jing
		{zg, "us", false},     // us complete "zhang" -> punc
		{zrm, "j", false},     // ziranma doesn't use ';'
	}
	for _, tc := range tests {
		if got := tc.tbl.AcceptsTrailingSemicolon(tc.raw); got != tc.want {
			t.Errorf("%s AcceptsTrailingSemicolon(%q) = %v, want %v", tc.tbl.Name, tc.raw, got, tc.want)
		}
	}
}

func TestCustomZeroInitialSelfScheme(t *testing.T) {
	custom := config.ShuangpinScheme{
		Name:               "custom-self",
		DisplayName:        "Custom Self",
		ZeroInitialMode:    config.ZeroInitialSelf,
		ZeroInitialKey:     'o',
		SingleKeyInitials:  true,
		AllowPartialPrefix: true,
		Initials:           map[string]byte{"zh": 'v', "ch": 'i', "sh": 'u'},
		Finals:             map[string]byte{"ai": 'l', "ang": 'h'},
	}
	tbl, err := CompileScheme(custom)
	if err != nil {
		t.Fatalf("CompileScheme custom: %v", err)
	}
	edges := tbl.BuildDAG("l", nil, nil)
	foundAI := false
	for _, e := range edges {
		if e.Syllable == "ai" && e.IsZeroInit && !e.IsPartial && e.RawLen == 1 {
			foundAI = true
		}
	}
	if !foundAI {
		t.Fatalf("expected 1-char zero-initial 'l' -> 'ai' in ZeroInitialSelf mode, got %+v", edges)
	}
}

func TestBuildDAGSeparatorAndJianpin(t *testing.T) {
	zrm := mustCompile(t, "ziranma")
	dict := &mockSyllDict{byName: map[string]uint16{
		"shuang": 1, "pin": 2, "xi": 3, "an": 4, "a": 5, "o": 6,
	}}

	// Explicit separator prevents 2-char merge across '\''
	edges := zrm.BuildDAG("x'i", dict, nil)
	for _, e := range edges {
		if e.RawLen == 2 {
			t.Fatalf("unexpected 2-char edge across separator: %+v", e)
		}
	}

	// Jianpin + exact in udpn
	edges = zrm.BuildDAG("udpn", dict, nil)
	var hasShuang, hasPin, hasPartialU bool
	for _, e := range edges {
		if e.Start == 0 && e.End == 2 && e.Syllable == "shuang" && e.SyllableID == 1 && !e.IsPartial {
			hasShuang = true
		}
		if e.Start == 2 && e.End == 4 && e.Syllable == "pin" && e.SyllableID == 2 && !e.IsPartial {
			hasPin = true
		}
		if e.Start == 0 && e.End == 1 && e.Syllable == "sh" && e.IsPartial {
			hasPartialU = true
		}
	}
	if !hasShuang || !hasPin || !hasPartialU {
		t.Fatalf("missing expected edges in udpn: shuang=%v pin=%v partialU=%v", hasShuang, hasPin, hasPartialU)
	}

	// AllowPartialPrefix=true, SingleKeyInitials=false -> partial only on trailing key
	sNoJianpin, _ := config.GetScheme("ziranma")
	sNoJianpin.SingleKeyInitials = false
	sNoJianpin.AllowPartialPrefix = true
	tblNoJianpin, _ := CompileScheme(sNoJianpin)
	edges = tblNoJianpin.BuildDAG("udp", dict, nil)
	for _, e := range edges {
		if e.IsPartial && e.Start != 2 {
			t.Fatalf("unexpected non-trailing partial edge when SingleKeyInitials=false: %+v", e)
		}
	}
}

func TestBuildDAGZeroAllocs(t *testing.T) {
	zrm := mustCompile(t, "ziranma")
	dict := &mockSyllDict{byName: map[string]uint16{
		"shuang": 1, "pin": 2, "shu": 3, "ru": 4, "fa": 5,
	}}
	buf := make([]DAGEdge, 0, 64)
	allocs := testing.AllocsPerRun(200, func() {
		buf = zrm.BuildDAG("udpnurfa", dict, buf[:0])
	})
	if allocs > 0 {
		t.Fatalf("BuildDAG allocated %.2f times per run, want 0", allocs)
	}
}

func BenchmarkBuildDAG(b *testing.B) {
	s, _ := config.GetScheme("ziranma")
	tbl, _ := CompileScheme(s)
	dict := &mockSyllDict{byName: map[string]uint16{"shuang": 1, "pin": 2, "shu": 3, "ru": 4, "fa": 5}}
	buf := make([]DAGEdge, 0, 64)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		buf = tbl.BuildDAG("udpnurfa", dict, buf[:0])
	}
}
