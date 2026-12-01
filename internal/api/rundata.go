package api

// rundata.go reads the artifacts `redline run` writes into a runs directory
// and assembles them into the shapes the web app renders. It never invents
// a number: every value here is either copied from an artifact or computed
// from measured agg rows, and anything Redline does not record is returned
// as absent so the UI can say "not recorded".

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Mohith26/redline/internal/replay"
	"github.com/Mohith26/redline/internal/version"

	_ "modernc.org/sqlite"
)

var errNotFound = errors.New("not found")

var idRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

// PhaseSpan is one orchestrator step with its recorded start and end.
type PhaseSpan struct {
	Name   string  `json:"name"`
	Start  string  `json:"start"`
	End    string  `json:"end,omitempty"`
	StartS float64 `json:"start_s"`
	EndS   float64 `json:"end_s,omitempty"`
}

// RunInfo describes one experiment (one rl-load invocation).
type RunInfo struct {
	ID        string          `json:"id"`
	StartedAt string          `json:"started_at,omitempty"`
	StartS    float64         `json:"start_s"`
	Phase     string          `json:"phase,omitempty"`
	LoadX     float64         `json:"load_x,omitempty"`
	Stats     replay.RunStats `json:"stats"`
	Baseline  bool            `json:"baseline"`
	// Trial is set for engines that write runs/<inv>/trials/ (one document
	// per trial with its verdict and lever timing).
	Trial *TrialMeta `json:"trial,omitempty"`

	path      string
	aggPath   string
	trialPath string
	trial     *replay.Trial
	trigOffer float64 // mean offered rps inside the recorded trigger band
	started   time.Time
	loadT0    time.Time
}

// Investigation is the assembled view of one runs/<inv> directory.
type Investigation struct {
	ID          string          `json:"id"`
	Target      string          `json:"target"`
	TargetRef   string          `json:"target_ref"`
	Profile     string          `json:"profile,omitempty"`
	Seed        *int64          `json:"seed,omitempty"`
	State       string          `json:"state"`
	CreatedAt   string          `json:"created_at,omitempty"`
	Budget      json.RawMessage `json:"budget,omitempty"`
	Phases      []PhaseSpan     `json:"phases"`
	ElapsedS    float64         `json:"elapsed_s"`
	Runs        []RunInfo       `json:"runs"`
	BaselineRPS float64         `json:"baseline_rps,omitempty"`
	FindingID   string          `json:"finding_id,omitempty"`
	Headline    string          `json:"headline,omitempty"`
	Confirmed   *bool           `json:"confirmed,omitempty"`
	KeyRun      string          `json:"key_run,omitempty"`
	Done        bool            `json:"done"`
	// Status is the engine's status for the investigation (summary.json),
	// for example CONFIRMED, CONFIRMED_UNEXPLAINED, NO_FINDING.
	Status string     `json:"status,omitempty"`
	Ledger *RunLedger `json:"ledger,omitempty"`

	dir     string
	created time.Time
	finding map[string]any
}

// scanRuns returns investigation directories under root (depth <= 2).
func scanRuns(root string) []string {
	if root == "" {
		return nil
	}
	var out []string
	var walk func(dir string, depth int)
	walk = func(dir string, depth int) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, e := range entries {
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") || e.Name() == "worktree" {
				continue
			}
			p := filepath.Join(dir, e.Name())
			if isInvDir(p) {
				out = append(out, p)
			} else if depth < 2 {
				walk(p, depth+1)
			}
		}
	}
	walk(root, 0)
	return out
}

func isInvDir(p string) bool {
	if _, err := os.Stat(filepath.Join(p, "state.db")); err == nil {
		return true
	}
	if hasTrials(p) {
		return true
	}
	m, _ := filepath.Glob(filepath.Join(p, "agg-*.jsonl"))
	return len(m) > 0
}

// findInvDir locates an investigation by id.
func findInvDir(root, id string) (string, error) {
	if !idRe.MatchString(id) {
		return "", errNotFound
	}
	for _, d := range scanRuns(root) {
		if filepath.Base(d) == id {
			return d, nil
		}
	}
	return "", errNotFound
}

func readJSONFile(p string) (map[string]any, bool) {
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil, false
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return nil, false
	}
	return m, true
}

func rawJSONFile(p string) json.RawMessage {
	raw, err := os.ReadFile(p)
	if err != nil || !json.Valid(raw) {
		return nil
	}
	return raw
}

type dbEvent struct {
	Step string
	Kind string
	At   time.Time
	ID   int64
}

// readDB reads the investigations row and events table, read-only.
func readDB(dir string) (row map[string]string, events []dbEvent) {
	p := filepath.Join(dir, "state.db")
	if _, err := os.Stat(p); err != nil {
		return nil, nil
	}
	db, err := sql.Open("sqlite", "file:"+p+"?mode=ro&_pragma=busy_timeout(2000)")
	if err != nil {
		return nil, nil
	}
	defer db.Close()
	row = map[string]string{}
	var id, tj, prof, bj, st, ca string
	var seed int64
	if err := db.QueryRow(`SELECT id, target_json, profile, seed, budget_json, state, created_at FROM investigations LIMIT 1`).Scan(&id, &tj, &prof, &seed, &bj, &st, &ca); err == nil {
		row = map[string]string{"id": id, "target_json": tj, "profile": prof, "seed": strconv.FormatInt(seed, 10), "budget_json": bj, "state": st, "created_at": ca}
	}
	rows, err := db.Query(`SELECT id, state, kind, at FROM events ORDER BY id`)
	if err != nil {
		return row, nil
	}
	defer rows.Close()
	for rows.Next() {
		var e dbEvent
		var at string
		if rows.Scan(&e.ID, &e.Step, &e.Kind, &at) != nil {
			continue
		}
		e.At, _ = time.Parse(time.RFC3339Nano, at)
		events = append(events, e)
	}
	return row, events
}

var aggNameRe = regexp.MustCompile(`^agg-(-?\d+)-(\d+)\.jsonl$`)

// loadInvestigation assembles the investigation in dir. withRows controls
// whether agg files are parsed (needed for stats, cheap for small runs).
func loadInvestigation(dir string) (*Investigation, error) {
	inv := &Investigation{ID: filepath.Base(dir), dir: dir, Phases: []PhaseSpan{}, Runs: []RunInfo{}}
	row, events := readDB(dir)
	if row != nil && row["id"] != "" {
		inv.ID = row["id"]
		var tj struct {
			Kind string `json:"kind"`
			Ref  string `json:"ref"`
		}
		_ = json.Unmarshal([]byte(row["target_json"]), &tj)
		inv.TargetRef = tj.Ref
		inv.Profile = row["profile"]
		if s, err := strconv.ParseInt(row["seed"], 10, 64); err == nil {
			inv.Seed = &s
		}
		inv.State = row["state"]
		inv.CreatedAt = row["created_at"]
		inv.created, _ = time.Parse(time.RFC3339Nano, row["created_at"])
		if json.Valid([]byte(row["budget_json"])) {
			inv.Budget = json.RawMessage(row["budget_json"])
		}
	}
	// Phases from events.
	idx := map[string]int{}
	var first, last time.Time
	for _, e := range events {
		if first.IsZero() || e.At.Before(first) {
			first = e.At
		}
		if e.At.After(last) {
			last = e.At
		}
	}
	if inv.created.IsZero() {
		inv.created = first
	}
	for _, e := range events {
		i, ok := idx[e.Step]
		if !ok {
			idx[e.Step] = len(inv.Phases)
			inv.Phases = append(inv.Phases, PhaseSpan{Name: e.Step})
			i = len(inv.Phases) - 1
		}
		ps := &inv.Phases[i]
		switch e.Kind {
		case "start":
			ps.Start = e.At.UTC().Format(time.RFC3339Nano)
			ps.StartS = e.At.Sub(inv.created).Seconds()
		case "complete", "failed", "error":
			ps.End = e.At.UTC().Format(time.RFC3339Nano)
			ps.EndS = e.At.Sub(inv.created).Seconds()
			if e.Step == "REPORT" {
				inv.Done = true
			}
		}
	}
	if !last.IsZero() && !inv.created.IsZero() {
		inv.ElapsedS = last.Sub(inv.created).Seconds()
	}
	if inv.State == "DONE" {
		inv.Done = true
	}

	// Runs.
	if hasTrials(dir) {
		inv.Runs = loadTrialRuns(dir, inv.created)
		for i := range inv.Runs {
			inv.Runs[i].Phase = phaseAt(inv.Phases, inv.Runs[i].StartS)
			// A resumed investigation (--redo-from) records a step's span
			// only once, so runs of an earlier round fall outside every
			// span; the trial kind names the step that ran them.
			if k := inv.Runs[i].Trial; k != nil {
				if ph := phaseOfKind(k.Kind); ph != "" {
					inv.Runs[i].Phase = ph
				}
			}
		}
	}
	files, _ := filepath.Glob(filepath.Join(dir, "agg-*.jsonl"))
	for _, f := range files {
		m := aggNameRe.FindStringSubmatch(filepath.Base(f))
		if m == nil {
			continue
		}
		ns, _ := strconv.ParseInt(m[2], 10, 64)
		started := time.Unix(0, ns)
		ri := RunInfo{ID: strings.TrimSuffix(filepath.Base(f), ".jsonl"), path: f, started: started,
			StartedAt: started.UTC().Format(time.RFC3339Nano)}
		if !inv.created.IsZero() {
			ri.StartS = started.Sub(inv.created).Seconds()
		}
		ri.Phase = phaseAt(inv.Phases, ri.StartS)
		rows, err := replay.ReadAgg(f)
		if err == nil {
			ri.Stats = replay.Stats(rows)
		}
		inv.Runs = append(inv.Runs, ri)
	}
	sort.Slice(inv.Runs, func(i, j int) bool { return inv.Runs[i].started.Before(inv.Runs[j].started) })
	// Baseline: runs recorded during BASELINE; else the lowest offered rate.
	var base float64
	for i := range inv.Runs {
		if (inv.Runs[i].Phase == "BASELINE" || inv.Runs[i].Baseline) && inv.Runs[i].Stats.Rows > 0 {
			inv.Runs[i].Baseline = true
			if base == 0 {
				base = inv.Runs[i].Stats.OfferedMean
			}
		}
	}
	if base == 0 {
		for _, r := range inv.Runs {
			if r.Stats.Rows > 0 && (base == 0 || r.Stats.OfferedMean < base) {
				base = r.Stats.OfferedMean
			}
		}
	}
	inv.BaselineRPS = round2(base)
	if base > 0 {
		for i := range inv.Runs {
			inv.Runs[i].LoadX = round2(inv.Runs[i].Stats.OfferedMean / base)
			if inv.Runs[i].trigOffer > 0 {
				// Trial runs: measured offered load inside the trigger band
				// relative to the baseline trial's mean offered load.
				inv.Runs[i].LoadX = round2(inv.Runs[i].trigOffer / base)
			}
		}
	}

	// Finding.
	fm, _ := filepath.Glob(filepath.Join(dir, "finding-*.json"))
	for _, f := range fm {
		if strings.HasSuffix(f, ".replay.json") {
			continue
		}
		if m, ok := readJSONFile(f); ok {
			inv.finding = m
			if s, ok := m["id"].(string); ok {
				inv.FindingID = s
			}
			if s, ok := m["headline"].(string); ok {
				inv.Headline = s
			}
			if b, ok := m["confirmed"].(bool); ok {
				inv.Confirmed = &b
			}
			if tup, ok := m["redline_tuple"].(map[string]any); ok {
				if s, ok := tup["target"].(string); ok {
					inv.Target = s
				}
			}
			break
		}
	}
	inv.Ledger = readLedger(dir)
	if m, ok := readJSONFile(filepath.Join(dir, "summary.json")); ok {
		inv.Status, _ = m["status"].(string)
		if t, ok := m["target"].(string); ok && inv.Target == "" {
			inv.Target = t
		}
	}
	if inv.Target == "" && inv.TargetRef != "" {
		inv.Target = filepath.Base(inv.TargetRef)
	}
	if inv.Target == "" {
		inv.Target = inv.ID
	}
	if inv.State == "" {
		if inv.Done {
			inv.State = "DONE"
		} else {
			inv.State = "RUNNING"
		}
	}
	inv.KeyRun = keyRun(inv)
	return inv, nil
}

// phaseOfKind maps a trial kind written by the engine to the step that
// runs it.
func phaseOfKind(kind string) string {
	switch {
	case kind == "baseline":
		return "BASELINE"
	case kind == "trigger" || kind == "control" || kind == "escalation" || kind == "screen":
		return "TEST"
	case kind == "trace" || kind == "edgemap":
		return "TRACE"
	case strings.HasPrefix(kind, "verify"):
		return "VERIFY"
	}
	return ""
}

// phaseAt returns the step whose [start,end] contains t (seconds since
// creation). Steps without an end are treated as still running.
func phaseAt(ps []PhaseSpan, t float64) string {
	name := ""
	for _, p := range ps {
		if p.Start == "" {
			continue
		}
		end := p.EndS
		if p.End == "" {
			end = math.Inf(1)
		}
		if t >= p.StartS-0.5 && t <= end+0.5 {
			name = p.Name
		}
	}
	return name
}

// keyRun picks the experiment the finding page leads with: the non-baseline
// run (TEST or TRACE first) with the lowest tail goodput, ties broken by
// higher load. Selection uses only measured stats.
func keyRun(inv *Investigation) string {
	// Trial engines name the confirming trials in the finding; lead with the
	// first one that is not infra-invalid.
	if inv.finding != nil {
		if cs, ok := inv.finding["confirmations"].([]any); ok {
			for _, c := range cs {
				cm, _ := c.(map[string]any)
				ts, _ := cm["timeseries"].(string)
				id := strings.TrimSuffix(filepath.Base(ts), ".json")
				if r := inv.run(id); r != nil && r.Trial != nil && !r.Trial.InfraInvalid {
					return id
				}
			}
		}
	}
	best := -1
	score := func(r RunInfo) float64 { return r.Stats.GoodputTail - 0.001*r.LoadX }
	pref := func(r RunInfo) int {
		if r.Trial != nil {
			switch {
			case r.Trial.InfraInvalid:
				return 4
			case strings.HasPrefix(r.Trial.Kind, "verify"):
				return 2
			case r.Trial.Kind == "baseline", r.Trial.Kind == "control":
				return 3
			}
			return 0
		}
		switch r.Phase {
		case "TEST", "TRACE":
			return 0
		case "VERIFY", "FIX":
			return 2
		}
		if r.Baseline {
			return 3
		}
		return 1
	}
	for i, r := range inv.Runs {
		if r.Stats.Rows == 0 {
			continue
		}
		if best < 0 {
			best = i
			continue
		}
		b := inv.Runs[best]
		if pref(r) < pref(b) || (pref(r) == pref(b) && score(r) < score(b)) {
			best = i
		}
	}
	if best < 0 {
		return ""
	}
	return inv.Runs[best].ID
}

func (inv *Investigation) run(id string) *RunInfo {
	for i := range inv.Runs {
		if inv.Runs[i].ID == id {
			return &inv.Runs[i]
		}
	}
	return nil
}

// targetSLO reads traffic.slo_ms from repro.scenario.json or target.yaml.
func targetSLO(dir string) float64 {
	if m, ok := readJSONFile(filepath.Join(dir, "repro.scenario.json")); ok {
		if v, ok := m["slo_ms"].(float64); ok {
			return v
		}
	}
	f, err := os.Open(filepath.Join(dir, "worktree", "target.yaml"))
	if err != nil {
		return 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		l := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(l, "slo_ms:") {
			v, _ := strconv.ParseFloat(strings.TrimSpace(strings.TrimPrefix(l, "slo_ms:")), 64)
			return v
		}
	}
	return 0
}

// buildBundle builds a replay bundle for one run of an investigation.
func buildBundle(inv *Investigation, runID string) (*replay.Bundle, error) {
	r := inv.run(runID)
	if r == nil {
		return nil, errNotFound
	}
	if r.Trial != nil {
		top, err := replay.TopologyFromRunDir(inv.dir)
		if err != nil {
			return nil, err
		}
		return trialBundle(inv, r, top)
	}
	rows, err := replay.ReadAgg(r.path)
	if err != nil {
		return nil, err
	}
	top, err := replay.TopologyFromRunDir(inv.dir)
	if err != nil {
		return nil, err
	}
	return replay.BuildFromAgg(top, rows, replay.BuildOptions{
		RunID:       inv.ID + "/" + r.ID,
		SLOMS:       targetSLO(inv.dir),
		BaselineRPS: inv.BaselineRPS,
	}), nil
}

// Hypothesis card for the Case Board.
type caseCard struct {
	ID        string          `json:"id"`
	Class     string          `json:"class"`
	Author    string          `json:"author,omitempty"`
	Claim     string          `json:"claim"`
	Evidence  []evidence      `json:"evidence"`
	State     string          `json:"state"`
	Verdict   string          `json:"verdict,omitempty"`
	Predicted string          `json:"predicted_verdict,omitempty"`
	Falsifier string          `json:"falsifier,omitempty"`
	Prior     *float64        `json:"prior,omitempty"`
	Levers    []leverStatus   `json:"levers,omitempty"`
	Runs      []string        `json:"runs"`
	Raw       json.RawMessage `json:"raw,omitempty"`
	// Trial-engine fields: the engine's outcome status and reason, the
	// signals the hypothesis claimed and which ones the data showed
	// (Section 8.4), control runs, and where the hypothesis came from.
	Status         string                `json:"status,omitempty"`
	Reason         string                `json:"reason,omitempty"`
	Source         string                `json:"source,omitempty"`
	PlannerAdded   []string              `json:"planner_added,omitempty"`
	ClaimedSignals []string              `json:"claimed_signals,omitempty"`
	Signals        []replay.SignalResult `json:"signals,omitempty"`
	ControlRuns    []string              `json:"control_runs,omitempty"`
}

type evidence struct {
	File    string   `json:"file"`
	Line    int      `json:"line"`
	Quote   string   `json:"quote"`
	Excerpt *excerpt `json:"excerpt,omitempty"`
}

type excerpt struct {
	StartLine    int      `json:"start_line"`
	Lines        []string `json:"lines"`
	Source       string   `json:"source"`
	QuoteMatches bool     `json:"quote_matches"`
}

type leverStatus struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Class   string `json:"class"`
	Applied *bool  `json:"applied,omitempty"`
}

// readExcerpt returns lines around file:line from the investigation's
// worktree. If the worktree already has the fix applied (the cited quote
// is not on the cited line but fix.patch touches the file), the pre-fix
// text is reconstructed by reversing the patch hunks, and Source says so.
func readExcerpt(dir, file string, line, ctx int, quote string) *excerpt {
	clean := filepath.Clean(file)
	if strings.HasPrefix(clean, "..") || filepath.IsAbs(clean) {
		return nil
	}
	matches := func(ls []string) bool {
		return line >= 1 && line <= len(ls) && (quote == "" || strings.Contains(ls[line-1], quote))
	}
	// The hypothesis cited the code before any fix. The engine keeps the
	// pre-fix original of every file the fixer touched under fix.orig/
	// (the worktree holds the patched file once FIX ran), so read that
	// first.
	if raw, err := os.ReadFile(filepath.Join(dir, "fix.orig", clean)); err == nil {
		lines := strings.Split(string(raw), "\n")
		if line >= 1 && line <= len(lines) {
			return window(lines, line, ctx, "pre-fix original (fix.orig)", matches(lines))
		}
	}
	raw, err := os.ReadFile(filepath.Join(dir, "worktree", clean))
	if err != nil {
		return nil
	}
	lines := strings.Split(string(raw), "\n")
	source := "worktree"
	if !matches(lines) {
		for _, pp := range []string{filepath.Join(dir, "fix.patch"), filepath.Join(dir, "worktree", "fix.patch")} {
			pb, err := os.ReadFile(pp)
			if err != nil {
				continue
			}
			if pre, ok := reversePatch(lines, string(pb), clean); ok && matches(pre) {
				lines, source = pre, "pre-fix (fix.patch reversed)"
				break
			}
		}
	}
	if line < 1 || line > len(lines) {
		return nil
	}
	return window(lines, line, ctx, source, matches(lines))
}

func window(lines []string, line, ctx int, source string, ok bool) *excerpt {
	a := line - ctx
	if a < 1 {
		a = 1
	}
	b := line + ctx
	if b > len(lines) {
		b = len(lines)
	}
	return &excerpt{StartLine: a, Lines: lines[a-1 : b], Source: source, QuoteMatches: ok}
}

// reversePatch undoes the hunks of a unified diff for one file. It
// returns false if any hunk's new-side text is not found where expected.
func reversePatch(cur []string, patch, file string) ([]string, bool) {
	var hunks [][2][]string // old, new
	var starts []int
	inFile := false
	var oldL, newL []string
	flush := func() {
		if oldL != nil || newL != nil {
			hunks = append(hunks, [2][]string{oldL, newL})
		}
		oldL, newL = nil, nil
	}
	hunkRe := regexp.MustCompile(`^@@ -\d+(?:,\d+)? \+(\d+)(?:,\d+)? @@`)
	for _, l := range strings.Split(patch, "\n") {
		switch {
		case strings.HasPrefix(l, "diff --git "):
			flush()
			inFile = strings.HasSuffix(l, " b/"+file)
		case strings.HasPrefix(l, "+++ "):
			// File header; plain unified diffs (no "diff --git" line)
			// name the file only here.
			flush()
			name := strings.SplitN(strings.TrimPrefix(l, "+++ "), "\t", 2)[0]
			inFile = name == "b/"+file || name == file
		case !inFile, strings.HasPrefix(l, "--- "), strings.HasPrefix(l, "index "):
		case strings.HasPrefix(l, "@@"):
			flush()
			m := hunkRe.FindStringSubmatch(l)
			if m == nil {
				return nil, false
			}
			n, _ := strconv.Atoi(m[1])
			starts = append(starts, n)
			oldL, newL = []string{}, []string{}
		case strings.HasPrefix(l, "+"):
			newL = append(newL, l[1:])
		case strings.HasPrefix(l, "-"):
			oldL = append(oldL, l[1:])
		case strings.HasPrefix(l, " "):
			oldL = append(oldL, l[1:])
			newL = append(newL, l[1:])
		}
	}
	flush()
	if len(hunks) == 0 || len(hunks) != len(starts) {
		return nil, false
	}
	out := append([]string(nil), cur...)
	for i := len(hunks) - 1; i >= 0; i-- {
		st := starts[i] - 1
		nw := hunks[i][1]
		if st < 0 || st+len(nw) > len(out) {
			return nil, false
		}
		for k, l := range nw {
			if out[st+k] != l {
				return nil, false
			}
		}
		rest := append([]string(nil), out[st+len(nw):]...)
		out = append(append(out[:st], hunks[i][0]...), rest...)
	}
	return out, true
}

func caseBoard(inv *Investigation) []caseCard {
	if hasTrials(inv.dir) {
		return trialCaseBoard(inv)
	}
	hm, ok := readJSONFile(filepath.Join(inv.dir, "hypothesis.json"))
	if !ok {
		return []caseCard{}
	}
	c := caseCard{Runs: []string{}}
	c.ID, _ = hm["id"].(string)
	c.Class, _ = hm["class"].(string)
	c.Author, _ = hm["author"].(string)
	c.Claim, _ = hm["mechanism"].(string)
	c.Predicted, _ = hm["predicted_verdict"].(string)
	c.Falsifier, _ = hm["falsifier"].(string)
	if p, ok := hm["prior"].(float64); ok {
		c.Prior = &p
	}
	c.Raw = rawJSONFile(filepath.Join(inv.dir, "hypothesis.json"))
	if evs, ok := hm["evidence"].([]any); ok {
		for _, e := range evs {
			em, _ := e.(map[string]any)
			ev := evidence{}
			ev.File, _ = em["file"].(string)
			if l, ok := em["line"].(float64); ok {
				ev.Line = int(l)
			}
			ev.Quote, _ = em["quote"].(string)
			ev.Excerpt = readExcerpt(inv.dir, ev.File, ev.Line, 4, ev.Quote)
			c.Evidence = append(c.Evidence, ev)
		}
	}
	// Levers planned vs applied.
	if lm, ok := readJSONFile(filepath.Join(inv.dir, "levers_applied.json")); ok {
		applied := map[string]bool{}
		for _, key := range []string{"env_applied", "trigger_applied"} {
			if arr, ok := lm[key].([]any); ok {
				for _, a := range arr {
					am, _ := a.(map[string]any)
					id, _ := am["id"].(string)
					okv, _ := am["ok"].(bool)
					applied[id] = okv
				}
			}
		}
		if arr, ok := lm["planned"].([]any); ok {
			for _, a := range arr {
				am, _ := a.(map[string]any)
				ls := leverStatus{}
				ls.ID, _ = am["id"].(string)
				ls.Name, _ = am["name"].(string)
				ls.Class, _ = am["class"].(string)
				if v, ok := applied[ls.ID]; ok {
					vv := v
					ls.Applied = &vv
				}
				c.Levers = append(c.Levers, ls)
			}
		}
	}
	// State from recorded progress only.
	testDone, testStarted := false, false
	for _, p := range inv.Phases {
		if p.Name == "TEST" {
			testStarted = p.Start != ""
			testDone = p.End != ""
		}
	}
	switch {
	case inv.Confirmed != nil && *inv.Confirmed:
		c.State = "confirmed"
	case inv.Confirmed != nil && testDone:
		c.State = "not_confirmed"
	case testStarted && !testDone:
		c.State = "testing"
	case testDone:
		c.State = "tested"
	default:
		c.State = "suspected"
	}
	for _, r := range inv.Runs {
		if r.Phase == "TEST" || r.Phase == "TRACE" {
			c.Runs = append(c.Runs, r.ID)
		}
	}
	return []caseCard{c}
}

// headlinePart is a headline fragment; Run is set when the fragment is a
// number backed by a specific measured run.
type headlinePart struct {
	Text string `json:"text"`
	Run  string `json:"run,omitempty"`
	Note string `json:"note,omitempty"`
}

var numRe = regexp.MustCompile(`\d+(?:\.\d+)?x?`)

// linkHeadline splits the headline and links each number to the run that
// measured it: load multipliers go to the run whose measured load_x is
// closest; other numbers go to the key run.
func linkHeadline(inv *Investigation) []headlinePart {
	h := inv.Headline
	if h == "" {
		return nil
	}
	var parts []headlinePart
	last := 0
	for _, loc := range numRe.FindAllStringIndex(h, -1) {
		if loc[0] > last {
			parts = append(parts, headlinePart{Text: h[last:loc[0]]})
		}
		tok := h[loc[0]:loc[1]]
		p := headlinePart{Text: tok}
		if strings.HasSuffix(tok, "x") {
			want, _ := strconv.ParseFloat(strings.TrimSuffix(tok, "x"), 64)
			best, bd := "", math.Inf(1)
			for _, r := range inv.Runs {
				if r.Baseline || r.Stats.Rows == 0 {
					continue
				}
				if d := math.Abs(r.LoadX - want); d < bd {
					best, bd = r.ID, d
				}
			}
			if best != "" {
				p.Run = best
				p.Note = fmt.Sprintf("measured %.2fx of baseline", inv.run(best).LoadX)
			}
		} else if inv.KeyRun != "" {
			p.Run = inv.KeyRun
		}
		parts = append(parts, p)
		last = loc[1]
	}
	if last < len(h) {
		parts = append(parts, headlinePart{Text: h[last:]})
	}
	return parts
}

// findingView is everything the finding page renders.
type findingView struct {
	Investigation *Investigation  `json:"investigation"`
	Finding       json.RawMessage `json:"finding"`
	HeadlineParts []headlinePart  `json:"headline_parts"`
	Cards         []caseCard      `json:"cards"`
	Baseline      json.RawMessage `json:"baseline_verdict,omitempty"`
	EdgeTrace     json.RawMessage `json:"edge_trace,omitempty"`
	EdgeMap       json.RawMessage `json:"edge_map,omitempty"`
	Verify        json.RawMessage `json:"verify,omitempty"`
	Repro         *reproView      `json:"repro,omitempty"`
	Fix           *fixView        `json:"fix,omitempty"`
	FixRun        string          `json:"fix_run,omitempty"`
	FixRunNote    string          `json:"fix_run_note,omitempty"`
	// VerifyRuns are the runs verify.json counts (its trials list).
	// EarlierVerifyRuns are verify-kind runs it does not count: they come
	// from an earlier FIX and VERIFY round of a resumed investigation,
	// against a different patch, so they are not evidence for this one.
	VerifyRuns        []string       `json:"verify_runs,omitempty"`
	EarlierVerifyRuns []string       `json:"earlier_verify_runs,omitempty"`
	Provenance        map[string]any `json:"provenance"`
	Ledger            *RunLedger     `json:"ledger,omitempty"`
}

type reproView struct {
	Path     string          `json:"path"`
	Scenario json.RawMessage `json:"scenario"`
	Command  string          `json:"command"`
}

type fixView struct {
	Patch  string `json:"patch"`
	Status string `json:"status,omitempty"`
	Reason string `json:"reason,omitempty"`
}

func buildFindingView(inv *Investigation) (*findingView, error) {
	if inv.finding == nil {
		return nil, errNotFound
	}
	fv := &findingView{Investigation: inv, Cards: caseBoard(inv), HeadlineParts: linkHeadline(inv)}
	fv.Finding, _ = json.Marshal(inv.finding)
	fv.Baseline = rawJSONFile(filepath.Join(inv.dir, "baseline_verdict.json"))
	fv.EdgeTrace = rawJSONFile(filepath.Join(inv.dir, "edge_trace.json"))
	fv.EdgeMap = edgeMapMeasured(rawJSONFile(filepath.Join(inv.dir, "edge_map.json")), inv)
	fv.Ledger = inv.Ledger
	fv.Verify = rawJSONFile(filepath.Join(inv.dir, "verify.json"))
	if rm, ok := readJSONFile(filepath.Join(inv.dir, "repro.json")); ok {
		cmd, _ := rm["how_to_rerun"].(string)
		delete(rm, "confirming_trial") // shown in the trial list
		delete(rm, "how_to_rerun")
		sc, _ := json.Marshal(rm)
		fv.Repro = &reproView{Path: "repro.json", Scenario: sc, Command: cmd}
	} else if sc := rawJSONFile(filepath.Join(inv.dir, "repro.scenario.json")); sc != nil {
		fv.Repro = &reproView{Path: "repro.scenario.json", Scenario: sc,
			Command: "rl-load --scenario repro.scenario.json"}
	}
	for _, p := range []string{filepath.Join(inv.dir, "fix.patch"), filepath.Join(inv.dir, "worktree", "fix.patch")} {
		if b, err := os.ReadFile(p); err == nil && len(b) > 0 {
			fv.Fix = &fixView{Patch: string(b)}
			break
		}
	}
	if fm, ok := readJSONFile(filepath.Join(inv.dir, "fix.json")); ok {
		if fv.Fix == nil {
			fv.Fix = &fixView{}
		}
		if p, ok := fm["patch"].(string); ok && fv.Fix.Patch == "" {
			fv.Fix.Patch = p
		}
		fv.Fix.Status, _ = fm["status"].(string)
		fv.Fix.Reason, _ = fm["reason"].(string)
	}
	// Which verify runs belong to the recorded verify.json.
	counted := map[int]bool{}
	var vrec struct {
		Trials []int `json:"trials"`
	}
	if len(fv.Verify) > 0 && json.Unmarshal(fv.Verify, &vrec) == nil {
		for _, n := range vrec.Trials {
			counted[n] = true
		}
	}
	isCounted := func(r *RunInfo) bool {
		if r.Trial == nil {
			return r.Phase == "VERIFY"
		}
		if !strings.HasPrefix(r.Trial.Kind, "verify") {
			return false
		}
		return len(counted) == 0 || counted[r.Trial.N]
	}
	for i := range inv.Runs {
		r := &inv.Runs[i]
		if r.Trial == nil || !strings.HasPrefix(r.Trial.Kind, "verify") {
			continue
		}
		if isCounted(r) {
			fv.VerifyRuns = append(fv.VerifyRuns, r.ID)
		} else {
			fv.EarlierVerifyRuns = append(fv.EarlierVerifyRuns, r.ID)
		}
	}
	// Fix overlay: a counted verify run with the trigger on, at the load
	// closest to the key run; a repeat of the confirming trigger
	// (verify_trigger) wins over a re-trace probe at a harsher setting.
	if kr := inv.run(inv.KeyRun); kr != nil {
		best, bd, bestRetrace := "", math.Inf(1), true
		for i := range inv.Runs {
			r := &inv.Runs[i]
			if !isCounted(r) || r.Stats.Rows == 0 {
				continue
			}
			retrace := false
			if r.Trial != nil {
				if !r.Trial.TriggerOn {
					continue
				}
				retrace = strings.Contains(r.Trial.Kind, "retrace")
			}
			d := math.Abs(r.LoadX - kr.LoadX)
			if best == "" || (bestRetrace && !retrace) || (retrace == bestRetrace && d < bd) {
				best, bd, bestRetrace = r.ID, d, retrace
			}
		}
		if best != "" {
			fv.FixRun = best
			fr := inv.run(best)
			if bd > 0.1 {
				fv.FixRunNote = fmt.Sprintf("closest verify run is at %.2fx, the collapse run is at %.2fx; no verify run was recorded at the collapse load", fr.LoadX, kr.LoadX)
			} else {
				fv.FixRunNote = fmt.Sprintf("verify run at %.2fx, collapse run at %.2fx", fr.LoadX, kr.LoadX)
			}
		}
	}
	runIDs := []string{}
	for _, r := range inv.Runs {
		runIDs = append(runIDs, r.ID)
	}
	src := ""
	if mp, ok := inv.finding["mechanism_paragraph"].(string); ok {
		if i := strings.LastIndex(mp, "(source="); i >= 0 {
			src = strings.TrimSuffix(strings.TrimPrefix(mp[i:], "(source="), ")")
		}
	}
	fv.Provenance = map[string]any{
		"redline_version":   version.Version,
		"investigation_id":  inv.ID,
		"target_ref":        inv.TargetRef,
		"profile":           inv.Profile,
		"seed":              inv.Seed,
		"created_at":        inv.CreatedAt,
		"hypothesis_source": src,
		"budget":            inv.Budget,
		"run_ids":           runIDs,
	}
	return fv, nil
}

func round2(x float64) float64 { return math.Round(x*100) / 100 }
