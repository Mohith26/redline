package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Mohith26/redline/internal/safety"
	"github.com/Mohith26/redline/internal/traffic"
)

type noTXT struct{}

func (noTXT) LookupTXT(ctx context.Context, name string) ([]string, error) {
	return nil, context.Canceled
}

func urlScenario(target string, rate float64, dur time.Duration) *traffic.Scenario {
	return &traffic.Scenario{
		Target: target, Duration: dur,
		Rate:        traffic.RateSchedule{Kind: "constant", Start: rate},
		Mix:         traffic.Mix{Routes: []traffic.Route{{Method: "GET", Path: "/", Weight: 1}}},
		ClientRetry: traffic.ClientRetry{Max: 0, Backoff: "none", TimeoutMS: 1000},
		SLOMs:       500, ArrivalSeed: 1, TemplateSeed: 2, Users: 10,
	}
}

// TestURLModeRefusesWithoutProofAndOverCaps: no traffic without ownership
// proof, and plans over the caps are refused up front.
func TestURLModeRefusesWithoutProofAndOverCaps(t *testing.T) {
	tok, _ := safety.NewChallengeToken()
	var hits int
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == safety.ChallengePath {
			w.Write([]byte(tok))
			return
		}
		hits++
	}))
	defer srv.Close()
	v := safety.Verifier{Resolver: noTXT{}, Client: srv.Client()}
	ctx := context.Background()
	if _, err := prepareURLMode(ctx, urlScenario(srv.URL, 20, 10*time.Second), "", 0, false, v); err == nil {
		t.Fatal("missing token must be refused")
	}
	other, _ := safety.NewChallengeToken()
	if _, err := prepareURLMode(ctx, urlScenario(srv.URL, 20, 10*time.Second), other, 0, false, v); err == nil {
		t.Fatal("wrong token must be refused")
	}
	if _, err := prepareURLMode(ctx, urlScenario(srv.URL, 60, 10*time.Second), tok, 0, false, v); err == nil {
		t.Fatal("60 RPS without --max-rps must be refused")
	}
	if _, err := prepareURLMode(ctx, urlScenario(srv.URL, 200, 10*time.Second), tok, 200, false, v); err == nil {
		t.Fatal("--max-rps 200 without --i-own-this must be refused")
	}
	if _, err := prepareURLMode(ctx, urlScenario(srv.URL, 20, 16*time.Minute), tok, 0, false, v); err == nil {
		t.Fatal("16 min must be refused")
	}
	g, err := prepareURLMode(ctx, urlScenario(srv.URL, 200, 10*time.Second), tok, 200, true, v)
	if err != nil || g.limits.MaxRPS != 200 || g.proof.Method != "well_known" {
		t.Fatalf("valid url mode refused: %v", err)
	}
	if hits != 0 {
		t.Fatalf("%d requests reached the target during checks", hits)
	}
}

// TestURLModeAbortsOnSustainedErrors runs a real Runner against a target
// that fails every request, with the abort window shortened to 2 s, and
// checks the guard stops the run early. Also checks the rate cap clamps
// control-endpoint changes.
func TestURLModeAbortsOnSustainedErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
	defer srv.Close()
	rl, _ := OpenRecordLog(filepath.Join(t.TempDir(), "r.bin"))
	defer rl.Close()
	s := urlScenario(srv.URL, 40, 20*time.Second)
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	r, err := NewRunner(s, rl)
	if err != nil {
		t.Fatal(err)
	}
	lim, _ := safety.ResolveLimits(0, false)
	lim.AbortErrorWindow = 2 * time.Second
	g := &urlGuard{limits: lim}
	r.MaxRate = lim.MaxRPS
	r.SetRate(400)
	if r.GetRate() != 50 {
		t.Fatalf("rate not clamped to cap: %v", r.GetRate())
	}
	r.SetRate(40)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ctx, gcancel := context.WithCancel(ctx)
	go g.watch(ctx, r, gcancel)
	start := time.Now()
	r.Run(ctx)
	el := time.Since(start)
	if g.err() == nil || !strings.Contains(g.err().Error(), "error rate above 50%") {
		t.Fatalf("guard did not trip: %v", g.err())
	}
	if el > 10*time.Second {
		t.Fatalf("run not stopped early: %v", el)
	}
}
