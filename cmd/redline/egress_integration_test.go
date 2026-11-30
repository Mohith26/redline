//go:build integration

// Section 7.1 during a real `redline run`: target containers have no route to
// the internet unless target.yaml opts in, while the rl-lb ingress on
// 127.0.0.1 still reaches the entry service. The test starts `redline run`
// on a two-service synthetic target (python http.server, already a local
// image), waits until the fleet is up, probes outbound connectivity from
// inside each target container with `docker exec`, then stops the run and
// reaps everything by investigation label.
//
//	go test -tags integration -run TestRunTargetHasNoEgress -timeout 20m ./cmd/redline/
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Mohith26/redline/internal/sandbox"
)

const egressImage = "python:3.12-slim"

// egressProbe tries a TCP connect to a public IP and a DNS lookup.
const egressProbe = `import socket,sys
r=[]
try:
    socket.create_connection(("1.1.1.1",80),timeout=4).close(); r.append("tcp:open")
except Exception as e:
    r.append("tcp:blocked(%s)"%type(e).__name__)
try:
    socket.getaddrinfo("example.com",80); r.append("dns:resolved")
except Exception as e:
    r.append("dns:blocked(%s)"%type(e).__name__)
print(" ".join(r))`

func writeEgressTarget(t *testing.T, dir string, replicas int, egress bool) {
	t.Helper()
	serve := `mkdir -p /srv && echo ok > /srv/healthz && cd /srv && exec python -m http.server 8080`
	compose := fmt.Sprintf(`services:
  api:
    image: %s
    pull_policy: never
    command: ["sh", "-c", %q]
    ports: ["8080:8080"]
    depends_on: [store]
  store:
    image: %s
    pull_policy: never
    command: ["sh", "-c", %q]
`, egressImage, serve, egressImage, strings.ReplaceAll(serve, "8080", "8081"))
	ty := fmt.Sprintf("name: egressprobe\nentry: api\nport: 8080\nreplicas: %d\ndependencies: [store]\ntraffic:\n  baseline_rps: 20\n  slo_ms: 500\n", replicas)
	if egress {
		ty += "allow_egress: true\n"
	}
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(compose), 0o644)
	os.WriteFile(filepath.Join(dir, "target.yaml"), []byte(ty), 0o644)
}

type egressCase struct {
	Replicas        int               `json:"replicas"`
	AllowEgress     bool              `json:"allow_egress"`
	Investigation   string            `json:"investigation"`
	NetworkInternal string            `json:"network_internal"`
	Probes          map[string]string `json:"probes"`
	IngressStatus   int               `json:"ingress_status"`
	IngressErr      string            `json:"ingress_error,omitempty"`
	Pass            bool              `json:"pass"`
}

func runEgressCase(t *testing.T, bin, repo string, replicas int, egress bool) egressCase {
	tgt := filepath.Join(t.TempDir(), "egressprobe")
	writeEgressTarget(t, tgt, replicas, egress)
	runs := t.TempDir()
	cmd := exec.Command(bin, "run", tgt, "--llm", "none", "--method", "sweep", "--profile", "fast",
		"--runs-dir", runs, "--deadline", "6m", "--budget", "runs=1")
	cmd.Dir = repo
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { cmd.Wait(); pw.Close() }()
	res := egressCase{Replicas: replicas, AllowEgress: egress, Probes: map[string]string{}}
	invRE := regexp.MustCompile(`redline: investigation=(\S+)`)
	portRE := regexp.MustCompile(`\[FLEET_UP\] entry service \S+ on (127\.0\.0\.1:\d+)`)
	sc := bufio.NewScanner(pr)
	addr := ""
	deadline := time.Now().Add(5 * time.Minute)
	for sc.Scan() && time.Now().Before(deadline) {
		l := sc.Text()
		t.Log(l)
		if m := invRE.FindStringSubmatch(l); m != nil {
			res.Investigation = m[1]
		}
		if m := portRE.FindStringSubmatch(l); m != nil {
			addr = m[1]
			break
		}
	}
	// Keep draining the run's output so it never blocks on a full pipe.
	go func() {
		for sc.Scan() {
		}
	}()
	defer func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		if res.Investigation != "" {
			out, _ := exec.CommandContext(ctx, "docker", "ps", "-aq", "--filter", "label=redline.investigation="+res.Investigation).Output()
			for _, id := range strings.Fields(string(out)) {
				exec.CommandContext(ctx, "docker", "rm", "-f", id).Run()
			}
			sandbox.Reap(ctx, res.Investigation)
		}
	}()
	if addr == "" || res.Investigation == "" {
		t.Fatalf("fleet never came up (inv=%q)", res.Investigation)
	}
	ctx := context.Background()
	// The project network is internal unless the target opts in.
	nets, _ := exec.CommandContext(ctx, "docker", "network", "ls", "-q", "--filter", "label=redline.investigation="+res.Investigation).Output()
	for _, n := range strings.Fields(string(nets)) {
		out, _ := exec.CommandContext(ctx, "docker", "network", "inspect", n, "--format", "{{.Name}}={{.Internal}}").Output()
		s := strings.TrimSpace(string(out))
		if strings.HasSuffix(s, "_default=true") || strings.HasSuffix(s, "_default=false") {
			res.NetworkInternal = s
		}
	}
	// Probe from inside every target container (not the rl-lb ingress).
	ids, _ := exec.CommandContext(ctx, "docker", "ps", "-q", "--filter", "label=redline.investigation="+res.Investigation).Output()
	for _, id := range strings.Fields(string(ids)) {
		svc, _ := exec.CommandContext(ctx, "docker", "inspect", id, "--format", `{{index .Config.Labels "com.docker.compose.service"}}`).Output()
		name := strings.TrimSpace(string(svc))
		if name != "api" && name != "store" {
			continue
		}
		pctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		out, err := exec.CommandContext(pctx, "docker", "exec", id, "python", "-c", egressProbe).CombinedOutput()
		cancel()
		if err != nil {
			t.Fatalf("probe in %s: %v %s", name, err, out)
		}
		res.Probes[name+"/"+id[:12]] = strings.TrimSpace(string(out))
	}
	// The ingress still reaches the entry service (retry while the entry
	// process and rl-lb's health checks warm up).
	cl := &http.Client{Timeout: 3 * time.Second}
	for end := time.Now().Add(45 * time.Second); time.Now().Before(end); time.Sleep(time.Second) {
		resp, err := cl.Get("http://" + addr + "/healthz")
		if err != nil {
			res.IngressErr = err.Error()
			continue
		}
		res.IngressStatus = resp.StatusCode
		resp.Body.Close()
		if resp.StatusCode == 200 {
			res.IngressErr = ""
			break
		}
	}
	ok := len(res.Probes) >= 2 && res.IngressStatus == 200
	for _, p := range res.Probes {
		blocked := strings.Contains(p, "tcp:blocked") && strings.Contains(p, "dns:blocked")
		if egress {
			ok = ok && strings.Contains(p, "tcp:open")
		} else {
			ok = ok && blocked
		}
	}
	if egress {
		ok = ok && strings.HasSuffix(res.NetworkInternal, "=false")
	} else {
		ok = ok && strings.HasSuffix(res.NetworkInternal, "=true")
	}
	res.Pass = ok
	return res
}

func TestRunTargetHasNoEgress(t *testing.T) {
	if err := exec.Command("docker", "image", "inspect", egressImage).Run(); err != nil {
		t.Skipf("%s not present locally: %v", egressImage, err)
	}
	repo, _ := filepath.Abs("../..")
	binDir := t.TempDir()
	for _, b := range []string{"redline", "rl-load"} {
		c := exec.Command("go", "build", "-o", filepath.Join(binDir, b), "./cmd/"+b)
		c.Dir = repo
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", b, err, out)
		}
	}
	bin := filepath.Join(binDir, "redline")
	// Host control: does this machine have internet at all? If not, the
	// opt-in case cannot show an open route and is reported as skipped.
	hostNet := exec.Command("python3", "-c", "import socket;socket.create_connection(('1.1.1.1',80),timeout=4).close()").Run() == nil
	var cases []egressCase
	for _, c := range []struct {
		reps   int
		egress bool
	}{{1, false}, {3, false}, {1, true}} {
		if c.egress && !hostNet {
			t.Log("host has no internet; skipping the allow_egress control")
			continue
		}
		r := runEgressCase(t, bin, repo, c.reps, c.egress)
		t.Logf("case %+v", r)
		if !r.Pass {
			t.Errorf("egress case failed: %+v", r)
		}
		cases = append(cases, r)
	}
	if out := os.Getenv("REDLINE_EGRESS_OUT"); out != "" {
		b, _ := json.MarshalIndent(map[string]any{
			"study":             "S_sandbox_egress",
			"title":             "Section 7.1: target containers have no outbound internet during redline run unless target.yaml opts in",
			"command":           "REDLINE_EGRESS_OUT=" + out + " go test -tags integration -run TestRunTargetHasNoEgress -timeout 20m ./cmd/redline/",
			"host_has_internet": hostNet,
			"probe":             "inside each target container: TCP connect to 1.1.1.1:80 (4 s timeout) and DNS lookup of example.com; ingress GET /healthz via the rl-lb host port",
			"cases":             cases,
			"ts":                time.Now().Format(time.RFC3339),
		}, "", "  ")
		os.WriteFile(out, append(b, '\n'), 0o644)
	}
}
