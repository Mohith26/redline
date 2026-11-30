package safety

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type fakeResolver map[string][]string

func (f fakeResolver) LookupTXT(ctx context.Context, name string) ([]string, error) {
	if v, ok := f[name]; ok {
		return v, nil
	}
	return nil, errors.New("no such host")
}

func TestNewChallengeTokenRandom(t *testing.T) {
	a, _ := NewChallengeToken()
	b, _ := NewChallengeToken()
	if a == b || len(a) < 32 || !strings.HasPrefix(a, "redline-") {
		t.Fatalf("tokens %q %q", a, b)
	}
}

func TestVerifyOwnershipDNS(t *testing.T) {
	tok, _ := NewChallengeToken()
	v := Verifier{Resolver: fakeResolver{"_redline-challenge.example.com": {"other", tok}}, Client: &http.Client{Timeout: time.Second}, Scheme: "http"}
	p, err := VerifyOwnership(context.Background(), "example.com", tok, v)
	if err != nil || p.Method != "dns_txt" {
		t.Fatalf("proof=%+v err=%v", p, err)
	}
}

func TestVerifyOwnershipWellKnownTLS(t *testing.T) {
	tok, _ := NewChallengeToken()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == ChallengePath {
			w.Write([]byte(tok + "\n"))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "https://")
	p, err := VerifyOwnership(context.Background(), host, tok, Verifier{Resolver: fakeResolver{}, Client: srv.Client()})
	if err != nil || p.Method != "well_known" {
		t.Fatalf("proof=%+v err=%v", p, err)
	}
}

func TestVerifyOwnershipRefusals(t *testing.T) {
	tok, _ := NewChallengeToken()
	other, _ := NewChallengeToken()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(other)) // wrong token
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "https://")
	if _, err := VerifyOwnership(context.Background(), host, tok, Verifier{Resolver: fakeResolver{}, Client: srv.Client()}); !errors.Is(err, ErrNotProven) {
		t.Fatalf("wrong token must be refused: %v", err)
	}
	// A redirect to a page with the right token must not count.
	good := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(tok)) }))
	defer good.Close()
	redir := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, good.URL+ChallengePath, http.StatusFound)
	}))
	defer redir.Close()
	if _, err := VerifyOwnership(context.Background(), strings.TrimPrefix(redir.URL, "https://"), tok, Verifier{Resolver: fakeResolver{}, Client: redir.Client()}); err == nil {
		t.Fatal("redirect must not satisfy the challenge")
	}
	// No DNS, no server.
	if _, err := VerifyOwnership(context.Background(), "127.0.0.1:1", tok, Verifier{Resolver: fakeResolver{}, Client: &http.Client{Timeout: time.Second}}); err == nil {
		t.Fatal("unreachable host must be refused")
	}
	if _, err := VerifyOwnership(context.Background(), "example.com", "short", Verifier{Resolver: fakeResolver{"_redline-challenge.example.com": {"short"}}}); err == nil {
		t.Fatal("short token must be refused")
	}
}

func TestResolveLimits(t *testing.T) {
	cases := []struct {
		rps   float64
		own   bool
		want  float64
		isErr bool
	}{
		{0, false, 50, false},
		{30, false, 30, false},
		{50, false, 50, false},
		{51, false, 0, true},
		{200, true, 200, false},
		{500, true, 500, false},
		{501, true, 0, true},
	}
	for _, c := range cases {
		l, err := ResolveLimits(c.rps, c.own)
		if (err != nil) != c.isErr || (!c.isErr && l.MaxRPS != c.want) {
			t.Errorf("ResolveLimits(%v,%v)=%v,%v", c.rps, c.own, l.MaxRPS, err)
		}
		if !c.isErr && (l.MaxDuration != 15*time.Minute || l.AbortErrorRate != 0.5 || l.AbortErrorWindow != 30*time.Second) {
			t.Errorf("fixed caps wrong: %+v", l)
		}
	}
	l, _ := ResolveLimits(0, false)
	if l.CheckPlan(60, time.Minute) == nil || l.CheckPlan(50, 16*time.Minute) == nil || l.CheckPlan(50, 15*time.Minute) != nil {
		t.Error("CheckPlan caps wrong")
	}
	if l.ClampRate(80) != 50 {
		t.Error("ClampRate")
	}
}

func TestTrafficLeverOnly(t *testing.T) {
	for _, ok := range []string{"L1", "load", "L10", "mix_shift", "L11", "client_retry"} {
		if !TrafficLever(ok) {
			t.Errorf("%s should be allowed", ok)
		}
	}
	for _, no := range []string{"L2", "capacity_loss", "L5", "dep_latency", "L7", "partition", "L12", "lb_policy", "cpu_cores"} {
		if TrafficLever(no) {
			t.Errorf("%s must be refused in URL mode", no)
		}
	}
}

func TestGuardAbortsAfter30sOfErrors(t *testing.T) {
	l, _ := ResolveLimits(0, false)
	t0 := time.Unix(0, 0)
	g := NewGuard(l, t0)
	// 29 bad seconds, one good one, then 29 bad: no abort.
	s := 0
	step := func(req, errs int) error { s++; return g.Observe(t0.Add(time.Duration(s)*time.Second), 40, req, errs) }
	for i := 0; i < 29; i++ {
		if err := step(40, 30); err != nil {
			t.Fatalf("aborted early at %d: %v", i, err)
		}
	}
	if err := step(40, 10); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 29; i++ {
		if err := step(40, 21); err != nil {
			t.Fatalf("aborted early: %v", err)
		}
	}
	if err := step(40, 20); err != nil { // exactly 50% is not above 50%
		t.Fatalf("50%% is not above the cap: %v", err)
	}
	for i := 0; i < 29; i++ {
		step(40, 40)
	}
	if err := step(40, 40); !errors.Is(err, ErrAbort) {
		t.Fatalf("want abort after 30 s above 50%% errors, got %v", err)
	}
	if err := step(40, 0); !errors.Is(err, ErrAbort) {
		t.Fatal("guard must stay tripped")
	}
}

func TestGuardDurationAndRate(t *testing.T) {
	l, _ := ResolveLimits(0, false)
	t0 := time.Unix(0, 0)
	if err := NewGuard(l, t0).Observe(t0.Add(15*time.Minute+time.Second), 10, 10, 0); !errors.Is(err, ErrAbort) {
		t.Fatalf("duration cap: %v", err)
	}
	if err := NewGuard(l, t0).Observe(t0.Add(time.Second), 100, 100, 0); !errors.Is(err, ErrAbort) {
		t.Fatalf("rate cap: %v", err)
	}
	if err := NewGuard(l, t0).Observe(t0.Add(time.Second), 70, 70, 0); err != nil {
		t.Fatalf("Poisson variation at the cap must pass: %v", err)
	}
}

func TestChallengeInstructions(t *testing.T) {
	s := ChallengeInstructions("api.example.com:8443", "redline-abc")
	if !strings.Contains(s, "_redline-challenge.api.example.com") || !strings.Contains(s, "https://api.example.com:8443/.well-known/redline-challenge.txt") {
		t.Fatal(s)
	}
}

func TestVerifyOwnershipLoopbackHTTP(t *testing.T) {
	tok := "redline-loopback-token-0123456789"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == ChallengePath {
			w.Write([]byte(tok + "\n"))
			return
		}
		w.WriteHeader(404)
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	p, err := VerifyOwnership(context.Background(), host, tok, Verifier{Resolver: fakeResolver{}})
	if err != nil || p.Method != "well_known" || !strings.HasPrefix(p.Where, "http://") {
		t.Fatalf("loopback http proof: %+v %v", p, err)
	}
	if _, err := VerifyOwnership(context.Background(), host, tok+"x", Verifier{Resolver: fakeResolver{}}); err == nil {
		t.Fatal("wrong token must be refused")
	}
	if IsLoopbackHost("example.com:80") || !IsLoopbackHost("[::1]:9") || !IsLoopbackHost("localhost") {
		t.Fatal("IsLoopbackHost")
	}
}
