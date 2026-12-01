// loadgen.go runs rl-load as a container on the fleet's own network
// (the zoo harness's measurement path), instead of on the macOS host behind
// Docker Desktop's port forwarder. Under host load the forwarder added large
// generator lag (INCONCLUSIVE trials) and dropped requests before they
// reached rl-lb.
//
// The generator container:
//   - uses a small rl-load image built from cmd/rl-load and tagged by a
//     content hash of its sources (redline-rl-load:<sha12>,
//     redline.managed=true);
//   - is created on the project's rl-ingress bridge (so its control port
//     can be published on 127.0.0.1) and then connected to the project's
//     internal default network, where it reaches the ingress (rl-lb, or
//     rl-ingress for single-replica targets) by service name;
//   - gets 4 CPUs and GOMAXPROCS=4, so the Go runtime is never throttled;
//   - writes its per-second aggregate and per-request record log into the
//     trial directory through a bind mount, so callers read the same paths
//     as before.
//
// startLoadInFleet has the startLoad signature and returns only after the
// control endpoint answers, so the caller can start its trial clock then.
// REDLINE_GENERATOR=host keeps the old host generator.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	loadImageRepo   = "redline-rl-load"
	loadCPUs        = 4
	loadControlPort = 7071
)

// loadImageSources are the packages the rl-load binary is built from
// (cmd/rl-load and its in-module imports; TestLoadImageSourcesCoverDeps
// keeps this list honest).
var loadImageSources = []string{"cmd/rl-load", "internal/probe", "internal/safety", "internal/traffic", "internal/version"}

// generatorInFleet reports whether rl-load runs as a fleet container.
func generatorInFleet() bool {
	return strings.ToLower(os.Getenv("REDLINE_GENERATOR")) != "host"
}

var loadImageOnce struct {
	sync.Mutex
	tag string
}

// loadImageFiles lists the build inputs (non-test Go files of
// loadImageSources plus go.mod and go.sum), relative to root.
func loadImageFiles(root string) ([]string, error) {
	files := []string{"go.mod", "go.sum"}
	for _, d := range loadImageSources {
		ents, err := os.ReadDir(filepath.Join(root, d))
		if err != nil {
			return nil, err
		}
		for _, e := range ents {
			n := e.Name()
			if !e.IsDir() && strings.HasSuffix(n, ".go") && !strings.HasSuffix(n, "_test.go") {
				files = append(files, filepath.Join(d, n))
			}
		}
	}
	sort.Strings(files)
	return files, nil
}

// loadImageTag is the content-addressed image tag for the rl-load sources.
func loadImageTag(root string) (string, []string, error) {
	files, err := loadImageFiles(root)
	if err != nil {
		return "", nil, err
	}
	h := sha256.New()
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(root, f))
		if err != nil {
			return "", nil, err
		}
		fmt.Fprintf(h, "%s\x00", filepath.ToSlash(f))
		h.Write(b)
		h.Write([]byte{0})
	}
	io.WriteString(h, loadDockerfile)
	return loadImageRepo + ":" + hex.EncodeToString(h.Sum(nil))[:12], files, nil
}

const loadDockerfile = `FROM golang:1.26-alpine AS build
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 go build -ldflags="-s -w" -o /out/rl-load ./cmd/rl-load
FROM alpine:3.22
COPY --from=build /out/rl-load /usr/local/bin/rl-load
ENTRYPOINT ["/usr/local/bin/rl-load"]
`

// ensureLoadImage builds the rl-load image if its content tag is missing.
func ensureLoadImage(ctx context.Context) (string, error) {
	loadImageOnce.Lock()
	defer loadImageOnce.Unlock()
	if loadImageOnce.tag != "" {
		return loadImageOnce.tag, nil
	}
	root, err := repoRoot()
	if err != nil {
		return "", err
	}
	tag, files, err := loadImageTag(root)
	if err != nil {
		return "", err
	}
	if exec.CommandContext(ctx, "docker", "image", "inspect", tag).Run() != nil {
		tmp, err := os.MkdirTemp("", "rl-load-img-*")
		if err != nil {
			return "", err
		}
		defer os.RemoveAll(tmp)
		for _, f := range files {
			b, err := os.ReadFile(filepath.Join(root, f))
			if err != nil {
				return "", err
			}
			dst := filepath.Join(tmp, f)
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return "", err
			}
			if err := os.WriteFile(dst, b, 0o644); err != nil {
				return "", err
			}
		}
		if err := os.WriteFile(filepath.Join(tmp, "Dockerfile"), []byte(loadDockerfile), 0o644); err != nil {
			return "", err
		}
		fmt.Printf("[LOAD] building generator image %s\n", tag)
		if err := runCmd(ctx, "docker", []string{"build", "-q", "-t", tag, "--label", "redline.managed=true", tmp}, nil, 10*time.Minute); err != nil {
			return "", fmt.Errorf("build %s: %w", tag, err)
		}
	}
	loadImageOnce.tag = tag
	return tag, nil
}

var nonName = regexp.MustCompile(`[^a-zA-Z0-9_.-]+`)

// generatorRecord is written next to the trial aggregate as
// <agg>.generator.json: where rl-load ran and how it reached the fleet.
type generatorRecord struct {
	Where      string `json:"where"` // container | host
	Image      string `json:"image,omitempty"`
	Container  string `json:"container,omitempty"`
	Networks   string `json:"networks,omitempty"`
	CPUs       int    `json:"cpus,omitempty"`
	GOMAXPROCS int    `json:"gomaxprocs,omitempty"`
	Target     string `json:"target"`
	Control    string `json:"control"`
	ReadyAfter string `json:"control_ready_after,omitempty"`
}

func generatorRecordPath(aggPath string) string {
	return strings.TrimSuffix(aggPath, ".jsonl") + ".generator.json"
}

// loadArgs are the rl-load flags shared by both generators.
func (rc *runCtx) loadArgs(target string, rate float64, durS int, g genConfig, seed int64, aggPath, recPath, control string) []string {
	mixSlice := rc.target.Traffic.Mix
	if len(g.Mix) > 0 {
		mixSlice = g.Mix
	}
	args := []string{
		"--target", target,
		"--rate", fmt.Sprintf("%.2f", rate),
		"--duration", fmt.Sprintf("%ds", durS),
		"--warmup", "0s",
		"--slo-ms", strconv.Itoa(rc.target.Traffic.SLOMS),
		"--retry-max", strconv.Itoa(g.RetryMax),
		"--backoff", g.RetryBackoff,
		"--timeout-ms", strconv.Itoa(g.RetryTimeoutMS),
		"--arrival-seed", fmt.Sprintf("%d", uint64(seed)),
		"--template-seed", fmt.Sprintf("%d", uint64(seed^0xdead)),
		"--agg-json", aggPath,
		"--record-log", recPath,
		"--control", control,
	}
	if mix := mixAsFlag(mixSlice); mix != "" {
		args = append(args, "--mix", mix)
	}
	return args
}

// startLoadInFleet starts rl-load as a container on the fleet network. ctl
// is the 127.0.0.1:port the caller posts rate changes to (published to the
// container's control port). It returns once the control endpoint answers.
func (rc *runCtx) startLoadInFleet(ctx context.Context, rate float64, durS int, g genConfig, seed int64, aggPath, ctl string) (*loadProc, error) {
	img, err := ensureLoadImage(ctx)
	if err != nil {
		return nil, err
	}
	dir, err := filepath.Abs(filepath.Dir(aggPath))
	if err != nil {
		return nil, err
	}
	base := filepath.Base(aggPath)
	recBase := strings.TrimSuffix(base, ".jsonl") + ".rec"
	svc, port := rc.ingress()
	target := fmt.Sprintf("http://%s:%d", svc, port)
	_, hostPort, ok := strings.Cut(ctl, ":")
	if !ok {
		return nil, fmt.Errorf("control address %q has no port", ctl)
	}
	name := rc.projectName + "-load-" + nonName.ReplaceAllString(strings.TrimSuffix(base, ".jsonl"), "-")
	_ = exec.Command("docker", "rm", "-f", name).Run()
	create := []string{"create", "--rm", "--name", name,
		"--network", rc.projectName + "_rl-ingress",
		"--label", "redline.managed=true", "--label", "redline.investigation=" + rc.invID, "--label", "redline.role=generator",
		"--cpus", strconv.Itoa(loadCPUs), "-e", "GOMAXPROCS=" + strconv.Itoa(loadCPUs), "--memory", "512m",
		"-v", dir + ":/out",
		"-p", "127.0.0.1:" + hostPort + ":" + strconv.Itoa(loadControlPort),
		img}
	create = append(create, rc.loadArgs(target, rate, durS, g, seed, "/out/"+base, "/out/"+recBase, fmt.Sprintf("0.0.0.0:%d", loadControlPort))...)
	if out, err := runCmdCombinedQuiet(ctx, "docker", create, time.Minute); err != nil {
		return nil, fmt.Errorf("create generator: %w: %s", err, tailStr(out, 300))
	}
	rmGen := func() { _ = exec.Command("docker", "rm", "-f", name).Run() }
	if out, err := runCmdCombinedQuiet(ctx, "docker", []string{"network", "connect", rc.projectName + "_default", name}, time.Minute); err != nil {
		rmGen()
		return nil, fmt.Errorf("connect generator to the fleet network: %w: %s", err, tailStr(out, 300))
	}
	cctx, cancel := context.WithTimeout(ctx, time.Duration(durS+90)*time.Second)
	cmd := exec.CommandContext(cctx, "docker", "start", "-a", name)
	var eb bytes.Buffer
	cmd.Stderr = &eb
	cmd.Stdout = io.Discard
	t0 := time.Now()
	if err := cmd.Start(); err != nil {
		cancel()
		rmGen()
		return nil, err
	}
	stop := func() { cancel(); rmGen() }
	if err := waitControl(ctx, ctl, 30*time.Second); err != nil {
		stop()
		_ = cmd.Wait()
		return nil, fmt.Errorf("generator %s: %w (%s)", name, err, tailStr(eb.String(), 300))
	}
	_ = writeJSON(generatorRecordPath(aggPath), generatorRecord{
		Where: "container", Image: img, Container: name,
		Networks: rc.projectName + "_rl-ingress, " + rc.projectName + "_default",
		CPUs:     loadCPUs, GOMAXPROCS: loadCPUs, Target: target, Control: ctl,
		ReadyAfter: time.Since(t0).Round(time.Millisecond).String(),
	})
	return &loadProc{cmd: cmd, stderr: &eb, cancel: stop}, nil
}

// runCmdCombinedQuiet runs a command with a timeout and returns its output.
func runCmdCombinedQuiet(ctx context.Context, name string, args []string, timeout time.Duration) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out, err := exec.CommandContext(cctx, name, args...).CombinedOutput()
	return string(out), err
}
