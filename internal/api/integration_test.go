package api

import (
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Mohith26/redline/schemas"
)

// TestServeIntegration is the W6 "Playwright-free smoke": it starts a
// real net/http server with the embedded web/dist and asserts
//
//	GET /index.html       returns 200 and HTML
//	GET /api/replay/<inv>  returns 200 and a bundle that passes the schema
//
// A single socket is chosen on 127.0.0.1:0 so parallel test runs
// never collide.
func TestServeIntegration(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := &http.Server{
		Handler:           NewServerWith(Options{RunsDir: fixtureRuns}),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	base := "http://" + ln.Addr().String()

	// /index.html
	res, err := http.Get(base + "/index.html")
	if err != nil {
		t.Fatalf("index.html: %v", err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("index.html status %d", res.StatusCode)
	}
	body, _ := io.ReadAll(res.Body)
	if !strings.Contains(strings.ToLower(string(body)), "<html") {
		t.Fatalf("index.html did not look like HTML: %q", string(body))
	}

	// /api/replay/"+fixtureInv+" - plain JSON for the schema check
	req, _ := http.NewRequest("GET", base+"/api/replay/"+fixtureInv+"", nil)
	req.Header.Set("Accept-Encoding", "identity")
	res2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	defer res2.Body.Close()
	if res2.StatusCode != 200 {
		t.Fatalf("replay status %d", res2.StatusCode)
	}
	raw, _ := io.ReadAll(res2.Body)
	v, err := schemas.Get()
	if err != nil {
		t.Fatal(err)
	}
	if err := v.ValidateJSON(schemas.KindReplay, raw); err != nil {
		t.Fatalf("replay bundle fails schema: %v", err)
	}
}
