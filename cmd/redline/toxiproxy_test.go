package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const toxiCompose = `services:
  gw:
    image: python:3.12-slim
    environment:
      STORE_URL: "http://store:8081"
    ports:
      - "8080:8080"
    depends_on:
      - store
  store:
    image: python:3.12-slim
    environment:
      DB: "db:5432"
  db:
    image: postgres:16-alpine
    expose: ["5432"]
  orphan:
    image: python:3.12-slim
`

func TestDependencyPorts(t *testing.T) {
	got, missing := dependencyPorts(toxiCompose, []string{"store", "db", "orphan"})
	if len(got) != 2 || got[0] != (depEdge{"store", 8081}) || got[1] != (depEdge{"db", 5432}) {
		t.Fatalf("ports: %+v", got)
	}
	if len(missing) != 1 || missing[0] != "orphan" {
		t.Fatalf("missing: %v", missing)
	}
}

// The toxiproxy override must be valid compose on top of the target and the
// fleet override: dependencies only on their own internal network, the proxy
// carrying their names as aliases, admin port on 127.0.0.1.
func TestToxiproxyOverrideRenders(t *testing.T) {
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker not on PATH")
	}
	dir := t.TempDir()
	cf := filepath.Join(dir, "compose.yaml")
	os.WriteFile(cf, []byte(toxiCompose), 0o644)
	rc := &runCtx{invID: "inv_t", projectName: "rl-inv_t", runsDir: t.TempDir(), composeFile: cf,
		target: targetYAML{Entry: "gw", Port: 8080, Replicas: 3, Dependencies: []string{"store", "db"}, Traffic: targetTraffic{SLOMS: 500}}}
	rc.subnets = map[string]string{"default": "10.231.200.0/24", "rl-ingress": "10.231.201.0/24", "rl-dep-store": "10.231.202.0/24", "rl-dep-db": "10.231.203.0/24"}
	ov, err := rc.writeFleetOverride()
	if err != nil {
		t.Fatal(err)
	}
	rc.composeOverride = ov
	tox, missing, err := rc.writeToxiproxyOverride()
	if err != nil || tox == "" || len(missing) != 0 {
		t.Fatalf("%q %v %v", tox, missing, err)
	}
	out, err := exec.Command("docker", rc.composeArgs("config", "--format", "json")...).CombinedOutput()
	if err != nil {
		t.Fatalf("compose config: %v\n%s", err, out)
	}
	s := string(out)
	for _, want := range []string{`"subnet": "10.231.200.0/24"`, `"subnet": "10.231.201.0/24"`, `"subnet": "10.231.202.0/24"`, `"subnet": "10.231.203.0/24"`, `"rl-dep-store"`, `"rl-dep-db"`, `"rl-toxiproxy"`, `"host_ip": "127.0.0.1"`, `"target": 8474`} {
		if !strings.Contains(s, want) {
			t.Errorf("config lacks %s", want)
		}
	}
	cfg, _ := os.ReadFile(filepath.Join(rc.runsDir, "toxiproxy.json"))
	if !strings.Contains(string(cfg), `"upstream": "rl-inv_t-store-1:8081"`) || !strings.Contains(string(cfg), `"name": "db"`) {
		t.Fatalf("toxiproxy config: %s", cfg)
	}
	// Every project network is internal.
	if strings.Count(s, `"internal": true`) < 3 {
		t.Fatalf("expected default and both dependency networks internal:\n%s", s)
	}
}
