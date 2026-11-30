package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Mohith26/redline/internal/replay"
	"github.com/Mohith26/redline/schemas"
)

func TestInvestigationsList(t *testing.T) {
	srv := httptest.NewServer(NewServer())
	defer srv.Close()
	res, err := http.Get(srv.URL + "/api/investigations")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	var body struct {
		Investigations []map[string]any `json:"investigations"`
	}
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if len(body.Investigations) != 1 || body.Investigations[0]["id"] != "demo" {
		t.Fatalf("expected demo investigation, got %+v", body)
	}
}

func TestInvestigationDetail(t *testing.T) {
	srv := httptest.NewServer(NewServer())
	defer srv.Close()
	res, err := http.Get(srv.URL + "/api/investigations/demo")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	res2, _ := http.Get(srv.URL + "/api/investigations/missing")
	if res2.StatusCode != 404 {
		t.Fatalf("expected 404 for missing id, got %d", res2.StatusCode)
	}
}

func TestFindingDetail(t *testing.T) {
	srv := httptest.NewServer(NewServer())
	defer srv.Close()
	res, err := http.Get(srv.URL + "/api/findings/demo")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var body map[string]any
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body["id"] != "demo" {
		t.Fatalf("expected id=demo: %+v", body)
	}
	if _, ok := body["headline"].(string); !ok {
		t.Fatal("expected headline string")
	}
}

// TestReplayGoldenValidSchema is the golden test: GET /api/replay/demo
// returns a bundle that passes the ReplayBundle JSON Schema.
func TestReplayGoldenValidSchema(t *testing.T) {
	srv := httptest.NewServer(NewServer())
	defer srv.Close()

	// Plain JSON path (no gzip).
	req, _ := http.NewRequest("GET", srv.URL+"/api/replay/demo", nil)
	req.Header.Set("Accept-Encoding", "identity")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	raw, _ := io.ReadAll(res.Body)
	v, err := schemas.Get()
	if err != nil {
		t.Fatal(err)
	}
	if err := v.ValidateJSON(schemas.KindReplay, raw); err != nil {
		t.Fatalf("plain replay payload fails schema: %v", err)
	}

	// Gzip path.
	req2, _ := http.NewRequest("GET", srv.URL+"/api/replay/demo", nil)
	req2.Header.Set("Accept-Encoding", "gzip")
	// Disable the transport's automatic decode so we see raw gzip bytes.
	tr := &http.Transport{DisableCompression: true}
	cli := &http.Client{Transport: tr}
	res2, err := cli.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	defer res2.Body.Close()
	if ce := res2.Header.Get("Content-Encoding"); ce != "gzip" {
		t.Fatalf("expected Content-Encoding gzip, got %q", ce)
	}
	gz, err := gzip.NewReader(res2.Body)
	if err != nil {
		t.Fatalf("gunzip: %v", err)
	}
	raw2, _ := io.ReadAll(gz)
	if err := v.ValidateJSON(schemas.KindReplay, raw2); err != nil {
		t.Fatalf("gzipped replay payload fails schema: %v", err)
	}

	// Also round-trip through the replay package itself.
	if _, err := replay.Load(bytes.NewReader(raw2)); err != nil {
		t.Fatalf("Load failed on gzipped bytes: %v", err)
	}
}

func TestLiveSSEEmitsFrames(t *testing.T) {
	srv := httptest.NewServer(NewServer())
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/live/demo", nil)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	// Read a couple of events; we do not consume the whole stream.
	buf := make([]byte, 8192)
	n, _ := res.Body.Read(buf)
	chunk := string(buf[:n])
	if !strings.Contains(chunk, "event: topology") {
		t.Fatalf("expected topology event, got %q", chunk)
	}
}

func TestSPAFallback(t *testing.T) {
	srv := httptest.NewServer(NewServer())
	defer srv.Close()
	// Known-static /index.html must serve.
	res, err := http.Get(srv.URL + "/index.html")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("index.html status %d", res.StatusCode)
	}
	// Deep link (not a real file) must fall back to index.html.
	res2, err := http.Get(srv.URL + "/investigation/demo")
	if err != nil {
		t.Fatal(err)
	}
	defer res2.Body.Close()
	if res2.StatusCode != 200 {
		t.Fatalf("SPA deep link status %d", res2.StatusCode)
	}
}
