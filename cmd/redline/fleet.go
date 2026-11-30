// fleet.go builds the Section 7.2 fleet: the entry service runs as N replicas
// (target.yaml replicas) behind rl-lb, Redline's own load balancer, with
// dependencies run once each. The target's compose.yaml stays the source of
// truth for services; the engine only writes a compose override on top.
//
// rl-lb defaults (Section 7.2 leaves them open). They are identical to the
// zoo validation harness (bench/harness DefaultLB) so a target calibrated
// there behaves the same here: least_conn, a 5 s per-try upstream timeout
// (longer than every client timeout, so the LB adds no retry layer on slow
// responses), one retry on the next upstream (transport errors only),
// active /healthz checks every 1 s with a 300 ms timeout and 2 successes to
// mark healthy, no outlier ejection. target.yaml `lb_policy:` and
// `lb_upstream_timeout_ms:` override the first two.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/Mohith26/redline/internal/sandbox"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const rlLBImage = "redline-rl-lb:engine"

func (rc *runCtx) fleetMode() bool { return rc.target.Replicas > 1 }

// Fleet rl-lb defaults; keep in step with bench/harness DefaultLB.
const (
	defaultLBPolicy            = "least_conn"
	defaultLBUpstreamTimeoutMS = 5000
)

// lbPolicy is the fleet's default selection policy (target.yaml may override).
func (rc *runCtx) lbPolicy() string {
	if rc.target.LBPolicy != "" {
		return rc.target.LBPolicy
	}
	return defaultLBPolicy
}

// lbConfig renders the full rl-lb config with the given policy ("" means
// the fleet default).
func (rc *runCtx) lbConfig(policy string) []byte {
	if policy == "" {
		policy = rc.lbPolicy()
	}
	to := rc.target.LBUpstreamTimeoutMS
	if to <= 0 {
		to = defaultLBUpstreamTimeoutMS
	}
	ups := make([]string, 0, rc.target.Replicas)
	for i := 1; i <= rc.target.Replicas; i++ {
		ups = append(ups, fmt.Sprintf("http://%s-%s-%d:%d", rc.projectName, rc.target.Entry, i, rc.target.Port))
	}
	cfg := map[string]any{
		"listen_addr":      ":8080",
		"stats_addr":       ":9090",
		"upstreams":        ups,
		"policy":           policy,
		"upstream_timeout": fmt.Sprintf("%dms", to),
		"retry":            map[string]any{"enabled": true, "max_retries": 1},
		"outlier_ejection": map[string]any{"enabled": false},
		"active_health": map[string]any{
			"enabled": true, "path": "/healthz", "interval": "1000ms", "timeout": "300ms", "healthy_threshold": 2,
		},
	}
	b, _ := json.MarshalIndent(cfg, "", "  ")
	return b
}

// writeFleetOverride writes the compose override for fleet mode.
func (rc *runCtx) writeFleetOverride() (string, error) {
	if err := rc.pickHostPorts(); err != nil {
		return "", err
	}
	lbPath, _ := filepath.Abs(filepath.Join(rc.runsDir, "lb.json"))
	if err := os.WriteFile(lbPath, rc.lbConfig(""), 0o644); err != nil {
		return "", err
	}
	path := filepath.Join(rc.runsDir, "compose.override.yaml")
	lab := func(sb *strings.Builder) {
		sb.WriteString("    labels:\n")
		sb.WriteString("      redline.managed: \"true\"\n")
		sb.WriteString("      redline.investigation: \"" + rc.invID + "\"\n")
	}
	var sb strings.Builder
	// Section 7.1: the project network is internal (no route out); only
	// rl-lb also joins a second network so its ports can be published on
	// 127.0.0.1.
	sb.WriteString("networks:\n  default:\n")
	if !rc.target.AllowEgress {
		sb.WriteString("    internal: true\n")
	}
	sb.WriteString("    labels:\n      redline.managed: \"true\"\n      redline.investigation: \"" + rc.invID + "\"\n")
	sb.WriteString(sandbox.IPAMBlock("    ", rc.subnets["default"]))
	sb.WriteString("  " + sandbox.ComposeIngressService + ":\n")
	sb.WriteString("    labels:\n      redline.managed: \"true\"\n      redline.investigation: \"" + rc.invID + "\"\n")
	sb.WriteString(sandbox.IPAMBlock("    ", rc.subnets[sandbox.ComposeIngressService]))
	sb.WriteString("services:\n")
	sb.WriteString("  " + rc.target.Entry + ":\n")
	sb.WriteString("    ports: !reset []\n")
	sb.WriteString("    deploy:\n")
	sb.WriteString("      replicas: " + strconv.Itoa(rc.target.Replicas) + "\n")
	lab(&sb)
	for _, d := range rc.target.Dependencies {
		if d == "" {
			continue
		}
		sb.WriteString("  " + d + ":\n")
		sb.WriteString("    ports: !reset []\n")
		lab(&sb)
	}
	sb.WriteString("  rl-lb:\n")
	sb.WriteString("    image: " + rlLBImage + "\n")
	lab(&sb)
	sb.WriteString("    environment:\n      RL_LB_CONFIG: /etc/rl-lb/config.json\n")
	sb.WriteString("    volumes:\n      - \"" + lbPath + ":/etc/rl-lb/config.json:ro\"\n")
	sb.WriteString(fmt.Sprintf("    ports:\n      - \"127.0.0.1:%d:8080\"\n      - \"127.0.0.1:%d:9090\"\n", rc.hostPorts[0], rc.hostPorts[1]))
	sb.WriteString("    mem_limit: 128m\n")
	sb.WriteString("    networks: [default, " + sandbox.ComposeIngressService + "]\n")
	sb.WriteString("    depends_on: [" + rc.target.Entry + "]\n")
	return path, os.WriteFile(path, []byte(sb.String()), 0o644)
}

// pickHostPorts chooses two free loopback ports in 20000-32767, below the
// macOS and Linux ephemeral ranges, so the bound port is not stolen by an
// outgoing client socket between fleet restarts.
func (rc *runCtx) pickHostPorts() error {
	seed := time.Now().UnixNano()
	got := 0
	for i := 0; i < 400 && got < 2; i++ {
		p := 20000 + int((seed+int64(i)*7919)%12767)
		ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p))
		if err != nil {
			continue
		}
		ln.Close()
		if got == 1 && p == rc.hostPorts[0] {
			continue
		}
		rc.hostPorts[got] = p
		got++
	}
	if got < 2 {
		return fmt.Errorf("no free loopback port in 20000-32767")
	}
	return nil
}

// writeSingleOverride is the replicas=1 topology: the target's compose as
// written, sandboxed by internal/sandbox.ComposeOverride (internal network,
// no published target ports, one rl-lb ingress). The ingress host port is
// pinned to a loopback port picked by pickHostPorts so restarts can re-bind.
func (rc *runCtx) writeSingleOverride() (string, error) {
	if err := rc.pickHostPorts(); err != nil {
		return "", err
	}
	svcs := append([]string{}, rc.target.Dependencies...)
	ov, err := sandbox.ComposeOverride(sandbox.ComposeSpec{
		InvestigationID: rc.invID, Entry: rc.target.Entry, Port: rc.target.Port,
		Services: svcs, AllowEgress: rc.target.AllowEgress, IngressImage: rlLBImage,
		Subnets: rc.subnets,
	})
	if err != nil {
		return "", err
	}
	p := strconv.Itoa(rc.target.Port)
	ov = strings.Replace(ov, `"127.0.0.1::`+p+`"`, fmt.Sprintf(`"127.0.0.1:%d:%s"`, rc.hostPorts[0], p), 1)
	path := filepath.Join(rc.runsDir, "compose.override.yaml")
	return path, os.WriteFile(path, []byte(ov), 0o644)
}

// ingress returns the service and container port the load generator talks to.
func (rc *runCtx) ingress() (string, int) {
	if rc.fleetMode() {
		return "rl-lb", 8080
	}
	return sandbox.ComposeIngressService, rc.target.Port
}

// rebindPorts picks new host ports and rewrites the override (used when a
// restart could not re-bind the old port).
func (rc *runCtx) rebindPorts() error {
	var err error
	if rc.fleetMode() {
		rc.composeOverride, err = rc.writeFleetOverride()
	} else {
		rc.composeOverride, err = rc.writeSingleOverride()
	}
	return err
}

// The rl-lb in cmd/rl-lb builds a new http.Transport per proxied request; each
// keeps an idle upstream socket for 60 s, which exhausts sockets after about a
// minute at ~100 rps (found by the zoo validation work). Until that is fixed
// in cmd/rl-lb, the image is built from a temporary copy that shares one
// Transport. If cmd/rl-lb no longer has the per-request Transport, it is used
// unchanged.
var lbTransportRE = regexp.MustCompile(`Transport: &http\.Transport\{[\s\S]*?\n\t\t\},`)

const lbSharedTransportGo = `package main

import (
	"net"
	"net/http"
	"time"
)

var engineSharedTransport = &http.Transport{
	DialContext:         (&net.Dialer{Timeout: 2 * time.Second}).DialContext,
	MaxIdleConns:        2048,
	MaxIdleConnsPerHost: 256,
	IdleConnTimeout:     60 * time.Second,
}
`

func repoRoot() (string, error) {
	d, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(d, "cmd", "rl-lb", "Dockerfile")); err == nil {
			return d, nil
		}
		p := filepath.Dir(d)
		if p == d {
			return "", fmt.Errorf("cannot find the redline repo root (cmd/rl-lb) from the working directory")
		}
		d = p
	}
}

// ensureLBImage builds the rl-lb image if it is missing.
func ensureLBImage(ctx context.Context) error {
	if exec.CommandContext(ctx, "docker", "image", "inspect", rlLBImage).Run() == nil {
		return nil
	}
	root, err := repoRoot()
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "rl-lb-engine-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	for _, f := range []string{"go.mod", "go.sum"} {
		b, err := os.ReadFile(filepath.Join(root, f))
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(tmp, f), b, 0o644); err != nil {
			return err
		}
	}
	src := filepath.Join(root, "cmd", "rl-lb")
	dst := filepath.Join(tmp, "cmd", "rl-lb")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	ents, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	patched := false
	for _, e := range ents {
		n := e.Name()
		if e.IsDir() || strings.HasSuffix(n, "_test.go") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(src, n))
		if err != nil {
			return err
		}
		if n == "server.go" {
			out := lbTransportRE.ReplaceAll(b, []byte("Transport: engineSharedTransport,"))
			patched = string(out) != string(b)
			if patched {
				// Keep server.go's imports used after the block is removed.
				out = append(out, []byte("\nvar _ = net.Dialer{}\nvar _ = time.Second\n")...)
			}
			b = out
		}
		if err := os.WriteFile(filepath.Join(dst, n), b, 0o644); err != nil {
			return err
		}
	}
	if patched {
		if err := os.WriteFile(filepath.Join(dst, "engine_transport.go"), []byte(lbSharedTransportGo), 0o644); err != nil {
			return err
		}
	}
	bctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	return runCmd(bctx, "docker", []string{"build", "-q", "-t", rlLBImage, "--label", "redline.managed=true",
		"-f", filepath.Join(dst, "Dockerfile"), tmp}, nil, 0)
}

// networkNames lists every network the overrides define for this fleet.
func (rc *runCtx) networkNames() []string {
	n := []string{"default", sandbox.ComposeIngressService}
	for _, d := range rc.target.Dependencies {
		if d != "" {
			n = append(n, "rl-dep-"+d)
		}
	}
	return n
}

// allocSubnets gives every Redline network of this investigation an explicit
// /24 outside Docker's default pools (sandbox.AllocSubnets). salt changes the
// probe start after a collision.
func (rc *runCtx) allocSubnets(ctx context.Context, salt int) error {
	used, err := sandbox.UsedSubnets(ctx)
	if err != nil {
		return fmt.Errorf("list docker subnets: %w", err)
	}
	m, err := sandbox.AllocSubnets(fmt.Sprintf("%s#%d", rc.invID, salt), rc.networkNames(), used)
	if err != nil {
		return err
	}
	rc.subnets = m
	return nil
}

// writeOverrides (re)writes the fleet or single override and the toxiproxy
// override with the current subnets and host ports.
func (rc *runCtx) writeOverrides() error {
	var err error
	if rc.fleetMode() {
		rc.composeOverride, err = rc.writeFleetOverride()
	} else {
		rc.composeOverride, err = rc.writeSingleOverride()
	}
	if err != nil {
		return err
	}
	_, _, err = rc.writeToxiproxyOverride()
	return err
}
