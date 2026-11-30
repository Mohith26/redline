package probe

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestParsePercent(t *testing.T) {
	cases := []struct {
		in   string
		want float64
	}{
		{"12.5%", 12.5},
		{"0%", 0},
		{"", 0},
		{"abc", 0},
		{"  7.0 % ", 7.0},
	}
	for _, c := range cases {
		if got := parsePercent(c.in); got != c.want {
			t.Errorf("parsePercent(%q)=%v, want %v", c.in, got, c.want)
		}
	}
}

func TestParseSize(t *testing.T) {
	cases := []struct {
		in   string
		want uint64
	}{
		{"1024B", 1024},
		{"1KiB", 1024},
		{"1MiB", 1024 * 1024},
		{"1.5GiB", uint64(1.5 * 1024 * 1024 * 1024)},
		{"1kB", 1000},
		{"1MB", 1_000_000},
		{"", 0},
	}
	for _, c := range cases {
		if got := parseSize(c.in); got != c.want {
			t.Errorf("parseSize(%q)=%v, want %v", c.in, got, c.want)
		}
	}
}

func TestParseMemUsage(t *testing.T) {
	used, limit := parseMemUsage("512MiB / 2GiB")
	if used != 512*1024*1024 {
		t.Errorf("used=%d", used)
	}
	if limit != 2*1024*1024*1024 {
		t.Errorf("limit=%d", limit)
	}
}

func TestParseNetIO(t *testing.T) {
	in, out := parseNetIO("1.5kB / 3kB")
	if in != 1500 {
		t.Errorf("in=%d", in)
	}
	if out != 3000 {
		t.Errorf("out=%d", out)
	}
}

func TestProbeWriteTick(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ts.jsonl.gz")

	p := &Probe{
		RunID:    "run_test",
		Start:    time.Now(),
		Interval: time.Second,
		Gen: FuncGenerator(func() *GeneratorTick {
			return &GeneratorTick{
				OfferedRPS:      100,
				CompletedRPS:    99,
				Goodput2xxInSLO: 0.98,
				P50MS:           5, P95MS: 12, P99MS: 50,
				RetriesInFlight: 2,
				ScheduleLagPct:  0.4,
				ErrorsByClass:   map[string]int{"timeout": 1},
			}
		}),
	}
	if err := p.Open(path); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if err := p.WriteTick(context.Background(), time.Now().Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	// Read the gzipped file back and verify.
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	scanner := bufio.NewScanner(gz)
	n := 0
	for scanner.Scan() {
		var tk Tick
		if err := json.Unmarshal(scanner.Bytes(), &tk); err != nil {
			t.Fatalf("line %d: %v", n, err)
		}
		if tk.RunID != "run_test" {
			t.Errorf("run_id=%q", tk.RunID)
		}
		if tk.Generator == nil {
			t.Error("generator nil")
		} else if tk.Generator.OfferedRPS != 100 {
			t.Errorf("offered_rps=%v", tk.Generator.OfferedRPS)
		}
		n++
	}
	if n != 3 {
		t.Errorf("expected 3 ticks, got %d", n)
	}
}

func TestProbeLBSource(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"upstreams": []map[string]any{
				{"id": "u1", "in_flight": 3},
				{"id": "u2", "in_flight": 1},
			},
		})
	}))
	defer srv.Close()
	lb := &LBSource{URL: srv.URL + "/_lb/stats"}
	s := lb.CurrentStats()
	if s == nil {
		t.Fatal("nil stats")
	}
	if _, ok := s["upstreams"]; !ok {
		t.Errorf("no upstreams key: %v", s)
	}
}

func TestProbeHTTPGeneratorSource(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(GeneratorTick{
			OfferedRPS: 500, CompletedRPS: 499, Goodput2xxInSLO: 0.99,
			P50MS: 1, P95MS: 2, P99MS: 10, RetriesInFlight: 0, ScheduleLagPct: 0.1,
		})
	}))
	defer srv.Close()
	src := &HTTPGeneratorSource{URL: srv.URL + "/_rl/tick"}
	tk := src.CurrentTick()
	if tk == nil || tk.OfferedRPS != 500 {
		t.Errorf("tk=%+v", tk)
	}
}

func TestProbeHTTPGeneratorSourceError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
	}))
	defer srv.Close()
	src := &HTTPGeneratorSource{URL: srv.URL}
	if tk := src.CurrentTick(); tk != nil {
		t.Errorf("expected nil on 500, got %+v", tk)
	}
}

func TestProbeDockerSourceFakeRunner(t *testing.T) {
	// Simulate `docker stats --no-stream --format '{{json .}}'` output.
	fake := []byte(
		`{"ID":"abc","Name":"rl-worker1","CPUPerc":"14.2%","MemUsage":"32.5MiB / 2GiB","MemPerc":"1.58%","NetIO":"1kB / 2kB"}` + "\n" +
			`{"ID":"def","Name":"rl-worker2","CPUPerc":"0.2%","MemUsage":"8MiB / 2GiB","MemPerc":"0.39%","NetIO":"0B / 0B"}` + "\n",
	)
	d := &DockerSource{
		Label: "redline.managed=true",
		Runner: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			return fake, nil
		},
	}
	rows := d.CurrentStats(context.Background())
	if len(rows) != 2 {
		t.Fatalf("got %d rows", len(rows))
	}
	if rows[0].Name != "rl-worker1" || rows[0].CPUPct != 14.2 {
		t.Errorf("row0=%+v", rows[0])
	}
	if rows[0].MemBytes == 0 {
		t.Errorf("row0 mem bytes 0")
	}
}

func TestProbeRunInterval(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ts.jsonl.gz")
	p := &Probe{
		RunID:    "run_x",
		Start:    time.Now(),
		Interval: 50 * time.Millisecond,
		Gen:      FuncGenerator(func() *GeneratorTick { return &GeneratorTick{OfferedRPS: 1} }),
	}
	if err := p.Open(path); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 220*time.Millisecond)
	defer cancel()
	if err := p.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	// Should have about 4-5 ticks.
	n := p.NTicks()
	if n < 3 || n > 8 {
		t.Errorf("ticks=%d, want 3..8", n)
	}
}
