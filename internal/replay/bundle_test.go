package replay

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestRoundTripGzip(t *testing.T) {
	orig := realBundle(t)
	var buf bytes.Buffer
	if err := Write(&buf, orig); err != nil {
		t.Fatalf("Write: %v", err)
	}
	// gzip magic
	raw := buf.Bytes()
	if len(raw) < 2 || raw[0] != 0x1f || raw[1] != 0x8b {
		t.Fatalf("Write did not produce gzip output")
	}
	got, err := Load(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("Load gzip: %v", err)
	}
	assertEqual(t, orig, got)
}

func TestRoundTripJSON(t *testing.T) {
	orig := realBundle(t)
	var buf bytes.Buffer
	if err := WriteJSON(&buf, orig); err != nil {
		t.Fatalf("WriteJSON: %v", err)
	}
	got, err := Load(&buf)
	if err != nil {
		t.Fatalf("Load JSON: %v", err)
	}
	assertEqual(t, orig, got)
}

func TestLoadRejectsBadSchema(t *testing.T) {
	// A bundle with the wrong version constant must fail schema validation.
	bad := `{"version":2,"run_id":"x","topology":{"nodes":[],"edges":[]},"tick_hz":1,"frames":[],"goodput":[],"events":[]}`
	if _, err := Load(bytes.NewReader([]byte(bad))); err == nil {
		t.Fatal("expected load of version:2 to fail")
	}
}

func TestWriteRejectsBadSchema(t *testing.T) {
	bad := &Bundle{Version: 1, RunID: "x"} // missing required fields
	var buf bytes.Buffer
	if err := Write(&buf, bad); err == nil {
		t.Fatal("expected write of empty bundle to fail validation")
	}
}

func assertEqual(t *testing.T, want, got *Bundle) {
	t.Helper()
	wb, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	gb, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if string(wb) != string(gb) {
		t.Fatalf("round trip mismatch:\nwant: %s\ngot:  %s", wb, gb)
	}
}
