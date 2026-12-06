package main

type EvalCase struct {
	Category   string
	Name       string
	Context    string
	Keys       string
	Expected   string
	Acceptable []string
}

type UserBoostCase struct {
	Name        string
	Context     string
	Keys        string
	Text        string
	SyllableKey string
	BoostCount  int
}

func ShortWordCases() []EvalCase {
	return []EvalCase{
		{Category: "short", Name: "shuangpin", Keys: "udpn", Expected: "双拼"},
		{Category: "short", Name: "zhongguo", Keys: "vsgo", Expected: "中国"},
		{Category: "short", Name: "shurufa", Keys: "uurufa", Expected: "输入法"},
		{Category: "short", Name: "rengongzhineng", Keys: "rfgsving", Expected: "人工智能"},
		{Category: "short", Name: "chengxuyuan", Keys: "igxuyr", Expected: "程序员"},
		{Category: "short", Name: "gongzuo", Keys: "gszo", Expected: "工作"},
		{Category: "short", Name: "xuexi", Keys: "xtxi", Expected: "学习"},
		{Category: "short", Name: "shenghuo", Keys: "ugho", Expected: "生活"},
		{Category: "short", Name: "beijing", Keys: "bzjy", Expected: "北京"},
		{Category: "short", Name: "shanghai", Keys: "uhhl", Expected: "上海"},
		{Category: "short", Name: "tianqi", Keys: "tmqi", Expected: "天气"},
		{Category: "short", Name: "wenti", Keys: "wfti", Expected: "问题"},
		{Category: "short", Name: "xitong", Keys: "xits", Expected: "系统"},
		{Category: "short", Name: "shuju", Keys: "uuju", Expected: "数据"},
		{Category: "short", Name: "shijian", Keys: "uijm", Expected: "时间"},
		{Category: "short", Name: "pengyou", Keys: "pgyb", Expected: "朋友"},
		{Category: "short", Name: "diannao", Keys: "dmnk", Expected: "电脑"},
		{Category: "short", Name: "shouji", Keys: "ubji", Expected: "手机"},
		{Category: "short", Name: "ruanjian", Keys: "rrjm", Expected: "软件"},
		{Category: "short", Name: "zhongwen", Keys: "vswf", Expected: "中文"},
		{Category: "short", Name: "yuyan", Keys: "yuyj", Expected: "语言"},
		{Category: "short", Name: "gongsi", Keys: "gssi", Expected: "公司"},
		{Category: "short", Name: "wenhua", Keys: "wfhw", Expected: "文化"},
		{Category: "short", Name: "kaifa", Keys: "klfa", Expected: "开发"},
		{Category: "short", Name: "huanying", Keys: "hryy", Expected: "欢迎"},
	}
}

func ZeroInitialAndJianpinCases() []EvalCase {
	return []EvalCase{
		{Category: "zero_jianpin", Name: "anquan", Keys: "ojqr", Expected: "安全"},
		{Category: "zero_jianpin", Name: "aihu", Keys: "olhu", Expected: "爱护"},
		{Category: "zero_jianpin", Name: "anpai", Keys: "ojpl", Expected: "安排"},
		{Category: "zero_jianpin", Name: "ouran", Keys: "obrj", Expected: "偶然"},
		{Category: "zero_jianpin", Name: "yinyue", Keys: "ynyt", Expected: "音乐"},
		{Category: "zero_jianpin", Name: "a", Keys: "oa", Expected: "啊"},
		{Category: "zero_jianpin", Name: "o", Keys: "oo", Expected: "哦"},
		{Category: "zero_jianpin", Name: "e", Keys: "oe", Expected: "额"},
		{Category: "zero_jianpin", Name: "ai", Keys: "ol", Expected: "爱"},
		{Category: "zero_jianpin", Name: "an", Keys: "oj", Expected: "安"},
		{Category: "zero_jianpin", Name: "partial_zhongguo", Keys: "vsg", Expected: "中国"},
		{Category: "zero_jianpin", Name: "partial_beijing", Keys: "bzj", Expected: "北京"},
		{
			Category:   "zero_jianpin",
			Name:       "jianpin_sh",
			Keys:       "u",
			Expected:   "是",
			Acceptable: []string{"是", "上", "说", "时", "十", "使", "手", "书", "数", "水", "生", "事"},
		},
		{
			Category:   "zero_jianpin",
			Name:       "jianpin_zh",
			Keys:       "v",
			Expected:   "中",
			Acceptable: []string{"中", "这", "在", "只", "之", "主", "着", "长", "种", "知", "正", "真"},
		},
	}
}

func SentenceCases() []EvalCase {
	return []EvalCase{
		{Category: "sentence", Name: "jintian_tianqi_zhen_bucuo", Keys: "jntmtmqivfbuco", Expected: "今天天气真不错"},
		{Category: "sentence", Name: "wo_xiang_yong_shuangpin_shurufa_dazi", Keys: "woxdysudpnuurufadazi", Expected: "我想用双拼输入法打字"},
		{Category: "sentence", Name: "kaiyuan_ruanjian_gaibian_shijie", Keys: "klyrrrjmglbmuijx", Expected: "开源软件改变世界"},
		{Category: "sentence", Name: "huanying_shiyong_zhongwen_shurufa", Keys: "hryyuiysvswfuurufa", Expected: "欢迎使用中文输入法"},
		{Category: "sentence", Name: "rengongzhineng_jishu_fazhan", Keys: "rfgsvingjiuufavj", Expected: "人工智能技术发展"},
		{Category: "sentence", Name: "women_yiqi_qu_beijing", Keys: "womfyiqiqubzjy", Expected: "我们一起去北京"},
		{Category: "sentence", Name: "zhe_shi_yige_hao_banfa", Keys: "veuiyigehkbjfa", Expected: "这是一个好办法"},
		{Category: "sentence", Name: "zaoshang_chi_shenme", Keys: "zkuhiiufme", Expected: "早上吃什么"},
		{Category: "sentence", Name: "meitian_jianchi_xuexi", Keys: "mztmjmiixtxi", Expected: "每天坚持学习"},
		{Category: "sentence", Name: "feichang_ganxie_ninde_bangzhu", Keys: "fzihgjxxnndebhvu", Expected: "非常感谢您的帮助"},
		{Category: "sentence", Name: "diannao_yunxing_sudu_hen_kuai", Keys: "dmnkypxysuduhfky", Expected: "电脑运行速度很快"},
		{Category: "sentence", Name: "qingwen_xianzai_jidian_le", Keys: "qywfxmzljidmle", Expected: "请问现在几点了"},
	}
}

func ContextCases() []EvalCase {
	return []EvalCase{
		{Category: "context", Name: "ctx_shuangpin", Context: "我想用", Keys: "udpn", Expected: "双拼"},
		{Category: "context", Name: "ctx_renmin", Context: "中国", Keys: "rfmn", Expected: "人民"},
		{Category: "context", Name: "ctx_tianqi", Context: "今天", Keys: "tmqi", Expected: "天气"},
		{Category: "context", Name: "ctx_feiji", Context: "飞", Keys: "ji", Expected: "机"},
		{Category: "context", Name: "ctx_ziji", Context: "自", Keys: "ji", Expected: "己"},
		{Category: "context", Name: "ctx_chengshi", Context: "城", Keys: "ui", Expected: "市"},
		{Category: "context", Name: "ctx_bushi", Context: "不", Keys: "ui", Expected: "是"},
		{Category: "context", Name: "ctx_ruanjian", Context: "软", Keys: "jm", Expected: "件"},
		{Category: "context", Name: "ctx_shijian", Context: "时", Keys: "jm", Expected: "间"},
		{Category: "context", Name: "ctx_nuli", Context: "努", Keys: "li", Expected: "力"},
	}
}

func UserMigrationCases() []UserBoostCase {
	return []UserBoostCase{
		{
			Name:        "user_shishi_homophone",
			Keys:        "uiui",
			Text:        "时事",
			SyllableKey: "shi shi",
			BoostCount:  12,
		},
		{
			Name:        "user_ziguang_shuangpin",
			Keys:        "zigdudpn",
			Text:        "紫光双拼",
			SyllableKey: "zi guang shuang pin",
			BoostCount:  10,
		},
		{
			Name:        "user_xiaohe_shuangpin",
			Keys:        "xcheudpn",
			Text:        "小鹤双拼",
			SyllableKey: "xiao he shuang pin",
			BoostCount:  10,
		},
		{
			Name:        "user_ziranma_shuangpin",
			Keys:        "zirjmaudpn",
			Text:        "自然码双拼",
			SyllableKey: "zi ran ma shuang pin",
			BoostCount:  10,
		},
		{
			Name:        "user_custom_phrase",
			Keys:        "ceuicitc",
			Text:        "测试词条",
			SyllableKey: "ce shi ci tiao",
			BoostCount:  10,
		},
	}
}

func LatencyCorpusSequences() []string {
	seqs := make([]string, 0, 48)
	for _, c := range ShortWordCases() {
		seqs = append(seqs, c.Keys)
	}
	for _, c := range ZeroInitialAndJianpinCases() {
		seqs = append(seqs, c.Keys)
	}
	for _, c := range SentenceCases() {
		seqs = append(seqs, c.Keys)
	}
	return seqs
}
