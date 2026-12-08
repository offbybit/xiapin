package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"shuangpin/config"
	"shuangpin/core"
	"shuangpin/core/dict"
	"shuangpin/core/userdb"
)

const maxDisplayCandidates = 10

type CandidateView struct {
	Rank        int                 `json:"rank"`
	Text        string              `json:"text"`
	SyllableKey string              `json:"syllable_key"`
	WordID      uint32              `json:"word_id"`
	Length      uint8               `json:"length"`
	Source      string              `json:"source"`
	Score       float64             `json:"score"`
	Breakdown   core.ScoreBreakdown `json:"breakdown"`
}

type KeyLatency struct {
	Key string  `json:"key"`
	Us  float64 `json:"us"`
}

type EvalResult struct {
	Scheme          string               `json:"scheme"`
	Mode            string               `json:"mode"`
	Punc            string               `json:"punc"`
	Width           string               `json:"width"`
	Context         string               `json:"context"`
	Keys            string               `json:"keys"`
	Preedit         core.Preedit         `json:"preedit"`
	CommitText      string               `json:"commit_text,omitempty"`
	Committed       []string             `json:"committed,omitempty"`
	Candidates      []CandidateView      `json:"candidates"`
	TotalCandidates int                  `json:"total_candidates"`
	PerKeyLatency   []KeyLatency         `json:"per_key_latency"`
	TotalUs         float64              `json:"total_us"`
	ContextSnapshot core.ContextSnapshot `json:"context_snapshot"`
}

func sourceName(s core.CandidateSource) string {
	switch s {
	case core.SourceDict:
		return "dict"
	case core.SourceUser:
		return "user"
	case core.SourceSentence:
		return "sentence"
	case core.SourcePrefix:
		return "prefix"
	case core.SourcePredict:
		return "predict"
	default:
		return fmt.Sprintf("unknown(%d)", s)
	}
}

func modeName(m core.InputMode) string {
	switch m {
	case core.ModeChinese:
		return "CN"
	case core.ModeEnglish:
		return "EN"
	default:
		return fmt.Sprintf("mode(%d)", m)
	}
}

func puncName(p core.PuncMode) string {
	switch p {
	case core.PuncChinese:
		return "CN"
	case core.PuncEnglish:
		return "EN"
	default:
		return fmt.Sprintf("punc(%d)", p)
	}
}

func widthName(w core.WidthMode) string {
	switch w {
	case core.WidthHalf:
		return "Half"
	case core.WidthFull:
		return "Full"
	default:
		return fmt.Sprintf("width(%d)", w)
	}
}

func contextSourceName(s core.ContextSource) string {
	switch s {
	case core.ContextNone:
		return "none"
	case core.ContextSurrounding:
		return "surrounding"
	case core.ContextRingBuffer:
		return "ring_buffer"
	default:
		return fmt.Sprintf("ctx(%d)", s)
	}
}

func keyEventFromRune(r rune) core.KeyEvent {
	switch r {
	case '\b', 0x7f:
		return core.KeyEvent{Keyval: 0xFF08, Name: "BackSpace"}
	case '\n', '\r':
		return core.KeyEvent{Keyval: 0xFF0D, Name: "Return"}
	case '\t':
		return core.KeyEvent{Keyval: 0xFF09, Name: "Tab"}
	case ' ':
		return core.KeyEvent{Keyval: 0x0020, Char: ' ', Name: "space"}
	default:
		return core.KeyEvent{Keyval: uint32(r), Char: r}
	}
}

func keyDisplayLabel(r rune) string {
	switch r {
	case '\b', 0x7f:
		return "<BS>"
	case '\n', '\r':
		return "<Enter>"
	case '\t':
		return "<Tab>"
	case ' ':
		return "<Space>"
	default:
		return string(r)
	}
}

func evalSequence(engine core.Engine, ctx string, keys string) EvalResult {
	return evalSequenceWithWait(engine, ctx, keys, 0, nil)
}

func evalSequenceWithWait(engine core.Engine, ctx string, keys string, waitPause time.Duration, asyncCh <-chan core.Action) EvalResult {
	if asyncCh != nil {
		for {
			select {
			case <-asyncCh:
			default:
				goto drained
			}
		}
	}
drained:
	engine.Reset()
	if ctx != "" {
		runeLen := len([]rune(ctx))
		engine.SetSurroundingText(ctx, runeLen, runeLen)
	}

	var lastAction core.Action
	var committed []string
	perKey := make([]KeyLatency, 0, len(keys))
	var totalUs float64

	for _, r := range keys {
		ev := keyEventFromRune(r)
		start := time.Now()
		act := engine.ProcessKey(ev)
		elapsedUs := float64(time.Since(start).Nanoseconds()) / 1000.0
		perKey = append(perKey, KeyLatency{
			Key: keyDisplayLabel(r),
			Us:  elapsedUs,
		})
		totalUs += elapsedUs
		if act.CommitText != "" {
			committed = append(committed, act.CommitText)
		}
		lastAction = act
	}

	if waitPause > 0 && asyncCh != nil && lastAction.Type == core.ActionUpdate && lastAction.Preedit.RawASCII != "" {
		timer := time.NewTimer(waitPause)
	waitLoop:
		for {
			select {
			case asyncAct := <-asyncCh:
				if asyncAct.Type == core.ActionUpdate &&
					asyncAct.Preedit.RawASCII == lastAction.Preedit.RawASCII &&
					(lastAction.ComposeGen == 0 || asyncAct.ComposeGen == lastAction.ComposeGen) {
					lastAction = asyncAct
					break waitLoop
				}
			case <-timer.C:
				break waitLoop
			}
		}
		timer.Stop()
	}

	limit := len(lastAction.Candidates)
	if limit > maxDisplayCandidates {
		limit = maxDisplayCandidates
	}
	cands := make([]CandidateView, 0, limit)
	for i := 0; i < limit; i++ {
		c := lastAction.Candidates[i]
		cands = append(cands, CandidateView{
			Rank:        i + 1,
			Text:        c.Text,
			SyllableKey: c.SyllableKey,
			WordID:      c.WordID,
			Length:      c.Length,
			Source:      sourceName(c.Source),
			Score:       c.Score,
			Breakdown:   c.Breakdown,
		})
	}

	st := engine.State()
	snap := engine.ContextSnapshot()

	return EvalResult{
		Scheme:          st.SchemeName,
		Mode:            modeName(st.Mode),
		Punc:            puncName(st.Punc),
		Width:           widthName(st.Width),
		Context:         ctx,
		Keys:            keys,
		Preedit:         lastAction.Preedit,
		CommitText:      lastAction.CommitText,
		Committed:       committed,
		Candidates:      cands,
		TotalCandidates: lastAction.TotalCandidates,
		PerKeyLatency:   perKey,
		TotalUs:         totalUs,
		ContextSnapshot: snap,
	}
}

func formatReport(res EvalResult) string {
	var b strings.Builder

	fmt.Fprintf(&b, "Scheme: %s | Mode: %s | Punc: %s | Width: %s\n",
		res.Scheme, res.Mode, res.Punc, res.Width)
	fmt.Fprintf(&b, "Context: %q (source=%s, valid=%v, effective=%q) | Keys: %q\n",
		res.Context,
		contextSourceName(res.ContextSnapshot.Source),
		res.ContextSnapshot.Valid,
		res.ContextSnapshot.EffectivePrefix,
		res.Keys,
	)

	if len(res.Committed) > 0 {
		fmt.Fprintf(&b, "Committed: %s\n", strings.Join(res.Committed, ""))
	}

	fmt.Fprintf(&b, "Preedit: display=%q raw=%q cursor=%d\n",
		res.Preedit.Display, res.Preedit.RawASCII, res.Preedit.CursorPos)

	if len(res.Preedit.Segments) == 0 {
		b.WriteString("Segments: (none)\n")
	} else {
		b.WriteString("Segments:")
		for i, seg := range res.Preedit.Segments {
			raw := string(seg.RawCode[:seg.RawLen])
			partialTag := ""
			if seg.IsPartial {
				partialTag = ",partial"
			}
			fmt.Fprintf(&b, " [%d:%q->%q(id=%d,%d..%d%s)]",
				i, raw, seg.Syllable, seg.SyllableID, seg.Start, seg.End, partialTag)
		}
		b.WriteByte('\n')
	}

	fmt.Fprintf(&b, "Candidates (showing %d of %d):\n", len(res.Candidates), res.TotalCandidates)
	if len(res.Candidates) == 0 {
		b.WriteString("  (none)\n")
	} else {
		fmt.Fprintf(&b, "  %-3s %-12s %-18s %-8s %8s %8s %8s %8s %8s %8s %8s %9s\n",
			"#", "Text", "Syllables", "Source", "LM", "WordFreq", "User", "Bigram", "LenPen", "Exact", "Rerank", "Total")
		for _, c := range res.Candidates {
			bd := c.Breakdown
			fmt.Fprintf(&b, "  %-3d %-12s %-18s %-8s %8.3f %8.3f %8.3f %8.3f %8.3f %8.3f %8.3f %9.3f\n",
				c.Rank,
				c.Text,
				c.SyllableKey,
				c.Source,
				bd.LMScore,
				bd.WordFreqScore,
				bd.UserFreqScore,
				bd.BigramScore,
				bd.LengthPenalty,
				bd.ExactMatchBonus,
				bd.RerankScore,
				bd.TotalScore,
			)
		}
	}

	b.WriteString("Latency (µs):")
	for _, kl := range res.PerKeyLatency {
		fmt.Fprintf(&b, " %s=%.1fµs", kl.Key, kl.Us)
	}
	fmt.Fprintf(&b, " | total=%.1fµs\n", res.TotalUs)

	return b.String()
}

type replAction struct {
	IsCommand bool
	Command   string
	Arg       string
	Context   string
	Keys      string
}

func parseREPLInput(line string) replAction {
	clean := strings.TrimRight(line, "\r\n")
	trimmed := strings.TrimSpace(clean)
	if trimmed == "" {
		return replAction{IsCommand: true, Command: "noop"}
	}
	if strings.HasPrefix(trimmed, ":") {
		fields := strings.Fields(trimmed[1:])
		if len(fields) == 0 {
			return replAction{IsCommand: true, Command: "help"}
		}
		cmd := strings.ToLower(fields[0])
		arg := ""
		if len(fields) > 1 {
			arg = strings.Join(fields[1:], " ")
		}
		return replAction{IsCommand: true, Command: cmd, Arg: arg}
	}
	if strings.EqualFold(trimmed, "exit") || strings.EqualFold(trimmed, "quit") {
		return replAction{IsCommand: true, Command: "quit"}
	}
	if idx := strings.IndexByte(clean, '|'); idx >= 0 {
		return replAction{
			Context: clean[:idx],
			Keys:    clean[idx+1:],
		}
	}
	return replAction{Keys: clean}
}

func availableSchemesList() string {
	schemes := config.BuiltinSchemes()
	names := make([]string, 0, len(schemes))
	for k := range schemes {
		names = append(names, k)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

func runREPL(engine core.Engine, in io.Reader, out io.Writer, asJSON bool, showPrompt bool) error {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 0, 4096), 64*1024)

	writePrompt := func() {
		if !showPrompt {
			return
		}
		st := engine.State()
		fmt.Fprintf(out, "ime[%s|%s|punc:%s]> ", st.SchemeName, modeName(st.Mode), puncName(st.Punc))
	}

	if showPrompt {
		fmt.Fprintf(out, "Shuangpin CLI Debugger (schemes: %s)\n", availableSchemesList())
		fmt.Fprintln(out, "Commands: :scheme <name>, :mode, :punc, :width, :reset, :help, :quit | Input: <keys> or <context>|<keys>")
	}

	for {
		writePrompt()
		if !scanner.Scan() {
			break
		}
		act := parseREPLInput(scanner.Text())
		if act.IsCommand {
			switch act.Command {
			case "noop":
				continue
			case "quit", "q":
				return nil
			case "help", "h":
				fmt.Fprintln(out, "Commands:")
				fmt.Fprintf(out, "  :scheme <name>   Switch Shuangpin scheme (%s)\n", availableSchemesList())
				fmt.Fprintln(out, "  :mode            Toggle CN/EN mode")
				fmt.Fprintln(out, "  :punc            Toggle Chinese/English punctuation")
				fmt.Fprintln(out, "  :width           Toggle Half/Full width")
				fmt.Fprintln(out, "  :reset           Reset composition & context")
				fmt.Fprintln(out, "  :quit            Exit REPL")
				fmt.Fprintln(out, "  <keys>           Decode Shuangpin keys")
				fmt.Fprintln(out, "  <context>|<keys> Set surrounding context and decode keys")
			case "scheme":
				if act.Arg == "" {
					st := engine.State()
					fmt.Fprintf(out, "Current scheme: %s (available: %s)\n", st.SchemeName, availableSchemesList())
					continue
				}
				if err := engine.SetScheme(act.Arg); err != nil {
					fmt.Fprintf(out, "Error setting scheme %q: %v (available: %s)\n", act.Arg, err, availableSchemesList())
					continue
				}
				fmt.Fprintf(out, "Scheme switched to %s\n", engine.State().SchemeName)
			case "mode":
				a := engine.ToggleMode()
				fmt.Fprintf(out, "Mode: %s\n", modeName(a.Mode))
			case "punc":
				a := engine.TogglePunc()
				fmt.Fprintf(out, "Punctuation: %s\n", puncName(a.Punc))
			case "width":
				a := engine.ToggleWidth()
				fmt.Fprintf(out, "Width: %s\n", widthName(a.Width))
			case "reset":
				engine.Reset()
				fmt.Fprintln(out, "Engine reset.")
			default:
				fmt.Fprintf(out, "Unknown command %q (type :help)\n", act.Command)
			}
			continue
		}

		res := evalSequence(engine, act.Context, act.Keys)
		if asJSON {
			enc := json.NewEncoder(out)
			enc.SetEscapeHTML(false)
			if err := enc.Encode(res); err != nil {
				return err
			}
		} else {
			fmt.Fprint(out, formatReport(res))
		}
	}

	return scanner.Err()
}

func resolveDictPath(flagVal string, cfg config.Config) string {
	if flagVal != "" {
		return flagVal
	}
	if _, err := os.Stat("data/shuangpin.dict"); err == nil {
		return "data/shuangpin.dict"
	}
	return cfg.Paths.DictPath
}

func isTerminal(f *os.File) bool {
	info, err := f.Stat()
	if err != nil {
		return false
	}
	return (info.Mode() & os.ModeCharDevice) != 0
}

func run(args []string, stdin io.Reader, stdout io.Writer, interactive bool) error {
	fs := flag.NewFlagSet("ime-cli", flag.ContinueOnError)
	fs.SetOutput(stdout)

	dictFlag := fs.String("dict", "", "path to shuangpin.dict binary dictionary")
	userdbFlag := fs.String("userdb", "", "path to userdb directory (uses temporary dir if omitted)")
	schemeFlag := fs.String("scheme", "", "shuangpin scheme name (ziranma, xiaohe, ms, ziguang, abc, zwzx, pyjj)")
	contextFlag := fs.String("context", "", "simulated surrounding text before cursor")
	keysFlag := fs.String("keys", "", "single-shot Shuangpin key sequence")
	jsonFlag := fs.Bool("json", false, "output structured JSON")
	configFlag := fs.String("config", "", "path to config JSON file")
	pageSizeFlag := fs.Int("page-size", 0, "candidate page size (1..10)")
	rerankModeFlag := fs.String("rerank-mode", "", "override reranker mode (noop, c_abi, uds_http)")
	waitPauseFlag := fs.Bool("wait-pause", false, "wait for async pause-mode rerank update in single-shot -keys mode")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	var cfg config.Config
	if *configFlag != "" {
		loaded, err := config.LoadConfig(*configFlag)
		if err != nil {
			return fmt.Errorf("load config %q: %w", *configFlag, err)
		}
		cfg = loaded
	} else {
		cfg = config.DefaultConfig()
	}

	if *schemeFlag != "" {
		s, ok := config.GetScheme(*schemeFlag)
		if !ok {
			return fmt.Errorf("unknown scheme %q (valid: %s)", *schemeFlag, availableSchemesList())
		}
		cfg.Scheme = s
	}
	if *rerankModeFlag != "" {
		mode := config.RerankerMode(strings.ToLower(strings.TrimSpace(*rerankModeFlag)))
		switch mode {
		case config.RerankerModeNoop:
			cfg.Reranker.Mode = mode
			cfg.Reranker.Enabled = false
		case config.RerankerModeCABI, config.RerankerModeUDSHTTP:
			cfg.Reranker.Mode = mode
			cfg.Reranker.Enabled = true
			if cfg.Reranker.RerankWeight == 0 {
				cfg.Reranker.RerankWeight = 1.0
			}
		default:
			return fmt.Errorf("unknown rerank-mode %q (valid: noop, c_abi, uds_http)", *rerankModeFlag)
		}
	}
	if *pageSizeFlag > 0 {
		if *pageSizeFlag > 10 {
			cfg.Keymap.PageSize = 10
		} else {
			cfg.Keymap.PageSize = *pageSizeFlag
		}
	}

	dictPath := resolveDictPath(*dictFlag, cfg)
	d, err := dict.Open(dictPath)
	if err != nil {
		return fmt.Errorf("open dict %q: %w", dictPath, err)
	}
	defer d.Close()

	userDir := *userdbFlag
	if userDir == "" {
		tmpDir, err := os.MkdirTemp("", "shuangpin-cli-userdb-*")
		if err != nil {
			return fmt.Errorf("create temp userdb dir: %w", err)
		}
		defer os.RemoveAll(tmpDir)
		userDir = tmpDir
	}

	u, err := userdb.Open(userDir)
	if err != nil {
		return fmt.Errorf("open userdb %q: %w", userDir, err)
	}
	defer u.Close()

	var asyncCh chan core.Action
	deps := core.EngineDeps{
		Dict: d,
		User: u,
	}
	if *waitPauseFlag {
		asyncCh = make(chan core.Action, 8)
		deps.OnAsyncUpdate = func(act core.Action) {
			select {
			case asyncCh <- act:
			default:
				select {
				case <-asyncCh:
				default:
				}
				select {
				case asyncCh <- act:
				default:
				}
			}
		}
	}

	engine, err := core.NewEngine(cfg, deps)
	if err != nil {
		return fmt.Errorf("create engine: %w", err)
	}
	defer engine.Close()

	if *keysFlag != "" {
		var waitDur time.Duration
		if *waitPauseFlag {
			pauseDelay := cfg.Reranker.PauseDelayMs
			if pauseDelay <= 0 {
				pauseDelay = 80
			}
			timeoutMs := cfg.Reranker.TimeoutMs
			if timeoutMs <= 0 {
				timeoutMs = 10
			}
			waitDur = time.Duration(pauseDelay+timeoutMs+50) * time.Millisecond
		}
		res := evalSequenceWithWait(engine, *contextFlag, *keysFlag, waitDur, asyncCh)
		if *jsonFlag {
			enc := json.NewEncoder(stdout)
			enc.SetEscapeHTML(false)
			enc.SetIndent("", "  ")
			return enc.Encode(res)
		}
		_, err := fmt.Fprint(stdout, formatReport(res))
		return err
	}

	return runREPL(engine, stdin, stdout, *jsonFlag, interactive)
}

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout, isTerminal(os.Stdin)); err != nil {
		fmt.Fprintf(os.Stderr, "ime-cli: %v\n", err)
		os.Exit(1)
	}
}
