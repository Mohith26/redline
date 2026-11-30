//go:build integration

package sandbox

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// egressProbe is run inside a container; it exits non-zero when the
// internet (a literal IP, so DNS cannot be the reason) is unreachable.
var egressProbe = []string{"wget", "-q", "-T", "4", "-O", "/dev/null", "http://1.1.1.1/"}

func ensureRLLBImage(t *testing.T) string {
	t.Helper()
	if out, err := exec.Command("docker", "images", "-q", DefaultIngressImage).Output(); err == nil && strings.TrimSpace(string(out)) != "" {
		return DefaultIngressImage
	}
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatal(err)
	}
	b := exec.Command("docker", "build", "-t", DefaultIngressImage, "-f", "cmd/rl-lb/Dockerfile", ".")
	b.Dir = strings.TrimSpace(string(root))
	if out, err := b.CombinedOutput(); err != nil {
		t.Fatalf("build rl-lb image: %v\n%s", err, out)
	}
	return DefaultIngressImage
}

func freeHostPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func getOK(url string, wait time.Duration) error {
	deadline := time.Now().Add(wait)
	var last error
	for time.Now().Before(deadline) {
		resp, err := http.Get(url)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				return nil
			}
			err = fmt.Errorf("status %d", resp.StatusCode)
		}
		last = err
		time.Sleep(300 * time.Millisecond)
	}
	return last
}

func lbScript(upstream string) []string {
	cfg, _ := json.Marshal(map[string]any{"listen_addr": ":8080", "stats_addr": ":9090", "upstreams": []string{upstream}, "policy": "round_robin"})
	return []string{"/bin/sh", "-c", fmt.Sprintf("printf '%%s' '%s' > /tmp/lb.json && exec /usr/local/bin/rl-lb -config /tmp/lb.json", cfg)}
}

// TestSandboxTargetHasNoEgressButLBReachable (Section 7.1): a target
// container on the default (internal) sandbox network cannot reach the
// internet, while rl-lb, published on 127.0.0.1, serves the target to the
// host. A second sandbox with the target.yaml egress opt-in shows the probe
// does detect reachability, so the first result is not vacuous.
func TestSandboxTargetHasNoEgressButLBReachable(t *testing.T) {
	echo := EnsureEchoImage(t)
	lb := ensureRLLBImage(t)
	run := func(t *testing.T, opts Options) (egressErr error) {
		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer cancel()
		invID := newInvID("net")
		sb := NewWithOptions(invID, opts)
		defer ReapOrFail(t, context.Background(), invID)
		if err := sb.Create(ctx); err != nil {
			t.Fatal(err)
		}
		tgt, err := sb.LaunchAndWait(ctx, LaunchSpec{Name: invID + "-tgt", NetworkAlias: "tgt", Image: echo,
			Env:       []string{"ECHO_ADDR=:8080"},
			Readiness: ReadinessCheck{Mode: "http", HTTPPath: "/healthz", Port: 8080, Timeout: 20 * time.Second}})
		if err != nil {
			t.Fatal(err)
		}
		hp := freeHostPort(t)
		if _, err := sb.Launch(ctx, LaunchSpec{Name: invID + "-lb", Image: lb, Entrypoint: lbScript("http://tgt:8080"),
			Ports: []string{fmt.Sprintf("%d:8080", hp)}}); err != nil {
			t.Fatal(err)
		}
		if err := getOK(fmt.Sprintf("http://127.0.0.1:%d/healthz", hp), 20*time.Second); err != nil {
			t.Fatalf("rl-lb not reachable from host on 127.0.0.1:%d: %v", hp, err)
		}
		out, err := runDocker(ctx, 0, "port", NamePrefix+invID+"-lb")
		if err != nil || !strings.Contains(out, "127.0.0.1:") || strings.Contains(out, "0.0.0.0") {
			t.Fatalf("lb port binding not loopback-only: %q %v", out, err)
		}
		_, egressErr = sb.Exec(ctx, tgt, egressProbe)
		return egressErr
	}
	t.Run("default_internal", func(t *testing.T) {
		if err := run(t, Options{}); err == nil {
			t.Fatal("target container reached http://1.1.1.1 from an internal sandbox network")
		} else {
			t.Logf("egress blocked as expected: %v", err)
		}
	})
	t.Run("egress_opt_in_control", func(t *testing.T) {
		if err := run(t, Options{AllowEgress: true}); err != nil {
			t.Fatalf("egress opt-in target could not reach the internet (probe would be vacuous): %v", err)
		}
	})
}

// TestComposeOverrideBlocksEgress applies ComposeOverride to a compose
// project whose entry publishes 8080 on all interfaces: after the override
// the entry has no published port and no egress, and the rl-ingress port on
// 127.0.0.1 serves it.
func TestComposeOverrideBlocksEgress(t *testing.T) {
	echo := EnsureEchoImage(t)
	lb := ensureRLLBImage(t)
	dir := t.TempDir()
	base := filepath.Join(dir, "compose.yaml")
	os.WriteFile(base, []byte("services:\n  edge:\n    image: "+echo+"\n    environment: {ECHO_ADDR: \":8080\"}\n    ports: [\"8080:8080\"]\n"), 0o644)
	invID := newInvID("compose")
	ov, err := ComposeOverride(ComposeSpec{InvestigationID: invID, Entry: "edge", Port: 8080, Services: []string{"edge"}, IngressImage: lb})
	if err != nil {
		t.Fatal(err)
	}
	ovPath := filepath.Join(dir, "override.yaml")
	os.WriteFile(ovPath, []byte(ov), 0o644)
	project := NamePrefix + invID
	compose := func(args ...string) (string, error) {
		c := exec.Command("docker", append([]string{"compose", "-f", base, "-f", ovPath, "--project-name", project}, args...)...)
		out, err := c.CombinedOutput()
		return string(out), err
	}
	defer func() {
		compose("down", "-v", "--remove-orphans")
		ReapOrFail(t, context.Background(), invID)
	}()
	if out, err := compose("up", "-d"); err != nil {
		t.Fatalf("compose up: %v\n%s\n%s", err, out, ov)
	}
	out, err := compose("port", ComposeIngressService, "8080")
	if err != nil {
		t.Fatalf("compose port: %v %s", err, out)
	}
	out = strings.TrimSpace(out)
	if !strings.HasPrefix(out, "127.0.0.1:") {
		t.Fatalf("ingress not bound to loopback: %q", out)
	}
	if err := getOK("http://"+out+"/healthz", 30*time.Second); err != nil {
		t.Fatalf("entry not reachable through rl-ingress at %s: %v", out, err)
	}
	// With no published port compose prints an error such as "invalid IP:0".
	if p, _ := compose("port", "edge", "8080"); regexp.MustCompile(`\d+\.\d+\.\d+\.\d+:[1-9]\d*`).MatchString(p) {
		t.Fatalf("entry service still publishes a host port: %q", p)
	}
	if o, err := compose(append([]string{"exec", "-T", "edge"}, egressProbe...)...); err == nil {
		t.Fatalf("compose entry container reached the internet: %s", o)
	}
}
