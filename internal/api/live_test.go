package api

import (
	"bufio"
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func copyDir(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		out := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(out, 0o755)
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		o, err := os.Create(out)
		if err != nil {
			return err
		}
		defer o.Close()
		_, err = io.Copy(o, in)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestLiveSSETailsRunningInvestigation turns a recorded investigation back
// into an unfinished one (removes its REPORT events and one agg file), then
// checks the live stream picks up a new run file and the REPORT completion
// as they are written, the way `redline run` writes them.
func TestLiveSSETailsRunningInvestigation(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, fixtureInv)
	copyDir(t, filepath.Join(fixtureRuns, fixtureInv), dir)
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`DELETE FROM events WHERE state = 'REPORT'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE investigations SET state = 'RUNNING'`); err != nil {
		t.Fatal(err)
	}
	held := filepath.Join(dir, "agg-203-1796031713375546000.jsonl")
	heldBytes, err := os.ReadFile(held)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(held); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(NewServerWith(Options{RunsDir: root}))
	defer srv.Close()
	res, err := http.Get(srv.URL + "/api/live/" + fixtureInv)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()

	lines := make(chan string, 4096)
	go func() {
		sc := bufio.NewScanner(res.Body)
		sc.Buffer(make([]byte, 0, 1<<16), 1<<22)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
	wait := func(want string, d time.Duration) bool {
		deadline := time.After(d)
		for {
			select {
			case l, ok := <-lines:
				if !ok {
					return false
				}
				if strings.Contains(l, want) {
					return true
				}
			case <-deadline:
				return false
			}
		}
	}
	if !wait(`"mode":"live"`, 5*time.Second) {
		t.Fatal("expected live mode")
	}
	if !wait("agg-202-1796031653183569000", 10*time.Second) {
		t.Fatal("expected existing runs to stream")
	}
	// The engine writes a new run file.
	if err := os.WriteFile(held, heldBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if !wait(`"run":"agg-203-1796031713375546000"`, 10*time.Second) {
		t.Fatal("new run file was not streamed")
	}
	// The engine finishes.
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := db.Exec(`INSERT INTO events (investigation_id, step_id, state, kind, at) VALUES (?, ?, 'REPORT', 'complete', ?)`, fixtureInv, fixtureInv+"/REPORT/0", now); err != nil {
		t.Fatal(err)
	}
	if !wait("event: done", 15*time.Second) {
		t.Fatal("stream did not finish after REPORT completed")
	}
}
