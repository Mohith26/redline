package intake

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseComposeMinimal(t *testing.T) {
	yaml := `services:
  gateway:
    image: x
    ports:
      - "8080:8080"
    depends_on:
      - mailbox
      - postgres
  mailbox:
    image: y
    ports:
      - "9000:9000"
  postgres:
    image: pg
`
	services, edges, err := parseComposeContent(yaml)
	if err != nil { t.Fatal(err) }
	if len(services) != 3 { t.Fatalf("got %d services: %+v", len(services), services) }
	if services[0].Port != 8080 { t.Fatalf("port=%d", services[0].Port) }
	if len(edges) != 2 { t.Fatalf("got %d edges", len(edges)) }
}

func TestDraftGoLock(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "main.go"), []byte(`package main

import "sync"

var sessionsMu sync.Mutex

func handle() {
	sessionsMu.Lock()
	defer sessionsMu.Unlock()
}
`), 0o644)
	sm, err := Draft(dir)
	if err != nil { t.Fatal(err) }
	if len(sm.Services) == 0 { t.Fatal("no services") }
	found := false
	for _, k := range sm.Services[0].Knobs {
		if k.Kind == "lock" {
			found = true
		}
	}
	if !found { t.Fatalf("no lock knob: %+v", sm.Services[0].Knobs) }
}

func TestDraftPythonFastAPI(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "app.py"), []byte(`from fastapi import FastAPI
app = FastAPI()

@app.get("/inbox/{user}")
def inbox(user: str):
    return {"user": user}
`), 0o644)
	sm, _ := Draft(dir)
	foundRoute := false
	for _, r := range sm.Routes {
		if r.Path == "/inbox/{user}" && r.Method == "GET" {
			foundRoute = true
		}
	}
	if !foundRoute { t.Fatalf("missing route: %+v", sm.Routes) }
}
