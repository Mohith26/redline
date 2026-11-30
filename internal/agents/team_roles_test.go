package agents

import (
	"context"
	"testing"

	"github.com/Mohith26/redline/internal/llm"
	"github.com/Mohith26/redline/internal/types"
)

type cannedProvider struct{ text string }

func (c cannedProvider) Name() string { return "canned" }
func (c cannedProvider) Generate(ctx context.Context, r llm.Request) (llm.Response, error) {
	return llm.Response{Text: c.text}, nil
}

func TestRankCandidatesKeepsEveryIDOnce(t *testing.T) {
	cands := []PlanCandidate{{ID: "a"}, {ID: "b"}, {ID: "c"}}
	order, _, err := RankCandidates(context.Background(), cannedProvider{`{"order":["c","zzz","c","a"]}`}, "m", cands, 10)
	if err != nil || len(order) != 3 || order[0] != "c" || order[1] != "a" || order[2] != "b" {
		t.Fatalf("order=%v err=%v", order, err)
	}
}

func TestProseRejectsNewNumbers(t *testing.T) {
	_, _, err := AnalystParagraph(context.Background(), cannedProvider{`{"mechanism_paragraph":"Goodput fell to 0.12 after 20 s."}`}, "m", "trigger 20 s", "min G 0.13", "")
	if err == nil {
		t.Fatal("invented number accepted")
	}
	s, _, err := AnalystParagraph(context.Background(), cannedProvider{`{"mechanism_paragraph":"Goodput fell to 0.13 after 20 s."}`}, "m", "trigger 20 s", "min G 0.13", "")
	if err != nil || s == "" {
		t.Fatalf("grounded paragraph rejected: %v", err)
	}
}

func TestCartographerKeepsOnlyCitedKnobs(t *testing.T) {
	lines := map[int]string{5: "var sessionsMu sync.Mutex", 9: "client := &http.Client{Timeout: 2 * time.Second}"}
	read := func(ctx context.Context, f string, l int) (string, error) { return lines[l], nil }
	ks, _, err := CartographerKnobs(context.Background(), cannedProvider{`{"knobs":[{"service":"g","kind":"lock","name":"sessionsMu","file":"m.go","line":6},{"service":"g","kind":"pool","name":"dbPool","file":"m.go","line":9}]}`}, "m", typesServiceMapEmpty(), "", read)
	if err != nil || len(ks) != 1 || ks[0].Name != "sessionsMu" || ks[0].Line != 5 {
		t.Fatalf("knobs=%+v err=%v", ks, err)
	}
}

func typesServiceMapEmpty() types.ServiceMap { return types.ServiceMap{} }
