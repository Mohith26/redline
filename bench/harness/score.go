package harness

// score.go: scoring of one bench cell against the answer key (truth.yaml).
//
// This file is the ONLY place the S1 runner reads truth.yaml, and it reads it
// after the investigation has finished. The investigation itself runs in a
// child `redline run` process that never sees the answer key (the engine
// excludes truth.yaml from its worktree copy, and cmd/ plus internal/ are
// barred from referencing it by internal/integrity).

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// TruthLoc is one file:line range from truth.yaml location.
type TruthLoc struct {
	File      string `json:"file"`
	LineStart int    `json:"line_start"`
	LineEnd   int    `json:"line_end"`
}

// AnswerKey is what scoring needs from truth.yaml.
type AnswerKey struct {
	Kind      string     `json:"kind"` // bug | control
	BugClass  string     `json:"bug_class"`
	Expected  string     `json:"expected_verdict"`
	Accepted  []string   `json:"accepted_verdicts"`
	Locations []TruthLoc `json:"locations"`
}

// LoadAnswerKey parses truth.yaml in targetDir. It accepts both location
// shapes used by the zoo:
//
//	location: {file, line_start, line_end} as an indented block, and
//	location: files: - {file: a, line_start: 1, line_end: 2} ...
func LoadAnswerKey(targetDir string) (AnswerKey, error) {
	zt, err := loadZooTruth(targetDir)
	if err != nil {
		return AnswerKey{}, err
	}
	ak := AnswerKey{Kind: "bug", BugClass: zt.BugClass, Expected: zt.ExpectedVerdict, Accepted: zt.AcceptedVerdicts()}
	if zt.Kind == "control" || zt.BugClass == "none" {
		ak.Kind = "control"
	}
	b, err := os.ReadFile(filepath.Join(targetDir, "truth.yaml"))
	if err != nil {
		return ak, err
	}
	ak.Locations = parseTruthLocations(string(b))
	return ak, nil
}

func parseTruthLocations(src string) []TruthLoc {
	var out []TruthLoc
	in := false
	var cur *TruthLoc
	flush := func() {
		if cur != nil && cur.File != "" {
			out = append(out, *cur)
		}
		cur = nil
	}
	for _, raw := range strings.Split(src, "\n") {
		line := strings.TrimRight(raw, " \r\t")
		trim := strings.TrimSpace(line)
		if trim == "" || strings.HasPrefix(trim, "#") {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))
		if indent == 0 {
			if in {
				flush()
			}
			in = strings.HasPrefix(trim, "location:")
			continue
		}
		if !in {
			continue
		}
		if strings.HasPrefix(trim, "- {") || strings.HasPrefix(trim, "-{") {
			flush()
			body := strings.TrimSpace(strings.TrimPrefix(trim, "-"))
			m := parseInlineMap(body)
			out = append(out, TruthLoc{File: m["file"], LineStart: atoi(m["line_start"]), LineEnd: atoi(m["line_end"])})
			continue
		}
		k, v := split2(trim, ":")
		v = unquote(v)
		switch k {
		case "file":
			flush()
			cur = &TruthLoc{File: v}
		case "line_start":
			if cur != nil {
				cur.LineStart, _ = strconv.Atoi(v)
			}
		case "line_end":
			if cur != nil {
				cur.LineEnd, _ = strconv.Atoi(v)
			}
		}
	}
	if in {
		flush()
	}
	return out
}

// Evidence is one cited file:line from a confirmed hypothesis.
type Evidence struct {
	File string `json:"file"`
	Line int    `json:"line"`
}

// ScoreInput is what the investigation reported.
type ScoreInput struct {
	Method           string
	FindingStatus    string // CONFIRMED | CONFIRMED_UNEXPLAINED | NO_FINDING | ...
	ConfirmedVerdict []string
	HypClass         string
	Evidence         []Evidence
}

// ScoreResult is the per-cell score (Section 14.3).
type ScoreResult struct {
	Found            bool   `json:"found"`
	MechanismCorrect *bool  `json:"mechanism_correct"` // nil for M0/M1: no mechanism to score
	MechanismNote    string `json:"mechanism_note,omitempty"`
	FalsePositives   int    `json:"false_positives"`
}

// HasMechanism reports whether a method produces a mechanism (hypothesis with
// class and code citations) that can be scored.
func HasMechanism(method string) bool {
	switch method {
	case "single_agent", "team", "extractor":
		return true
	}
	return false
}

func confirmedStatus(s string) bool {
	return strings.HasPrefix(strings.ToUpper(s), "CONFIRMED")
}

// Score applies Section 14.3: Found = the expected bad verdict was CONFIRMED
// (finding confirmed with a verdict in the accepted set); Mechanism correct =
// confirmed class equals truth class and a citation lies inside a truth range;
// false positives = confirmed findings on a control.
func Score(ak AnswerKey, in ScoreInput) ScoreResult {
	var r ScoreResult
	confirmed := confirmedStatus(in.FindingStatus)
	if ak.Kind == "control" {
		if confirmed {
			r.FalsePositives = 1
		}
		if HasMechanism(in.Method) {
			f := false
			r.MechanismCorrect = &f
			r.MechanismNote = "control: no planted mechanism"
		}
		return r
	}
	if confirmed {
		for _, v := range in.ConfirmedVerdict {
			if verdictIn(v, ak.Accepted) {
				r.Found = true
				break
			}
		}
	}
	if !HasMechanism(in.Method) {
		return r
	}
	ok := false
	switch {
	case !r.Found:
		r.MechanismNote = "not found"
	case in.HypClass != ak.BugClass:
		r.MechanismNote = "class " + in.HypClass + " != " + ak.BugClass
	default:
		hit := false
		for _, e := range in.Evidence {
			if citesInside(e, ak.Locations) {
				hit = true
				break
			}
		}
		if hit {
			ok = true
			r.MechanismNote = "class matches and a citation is inside the truth range"
		} else {
			r.MechanismNote = "class matches but no citation inside the truth range"
		}
	}
	r.MechanismCorrect = &ok
	return r
}

func normPath(p string) string {
	p = filepath.ToSlash(strings.TrimSpace(p))
	p = strings.TrimPrefix(p, "./")
	return p
}

func citesInside(e Evidence, locs []TruthLoc) bool {
	f := normPath(e.File)
	for _, l := range locs {
		lf := normPath(l.File)
		if (f == lf || strings.HasSuffix(f, "/"+lf) || strings.HasSuffix(lf, "/"+f)) && e.Line >= l.LineStart && e.Line <= l.LineEnd {
			return true
		}
	}
	return false
}
