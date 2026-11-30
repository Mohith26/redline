// Package sandbox manages per-investigation Docker networks, containers, and a
// label-scoped reaper for Redline.
//
// Implementation choice: we shell out to the `docker` CLI. Phase 0 already
// verified it is at /usr/local/bin/docker and the daemon is reachable. Shelling
// out keeps the Go module dependency footprint small and the behavior easy to
// audit. If we ever need streaming container logs, swap this for
// github.com/docker/docker/client in a small focused change.
//
// All resources this package creates carry two labels:
//
//	redline.investigation=<id>
//	redline.managed=true
//
// Container names are prefixed `rl-` (hard constraint, Section 0A.2 and Section
// 7.1). The reaper refuses to touch anything that is not labeled with the
// investigation id, so we can never remove something Redline did not create.
package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// LabelInvestigation is the label key used to scope every resource.
const LabelInvestigation = "redline.investigation"

// LabelManaged marks a resource as Redline-managed.
const LabelManaged = "redline.managed"

// NamePrefix is the required prefix for every container created here.
const NamePrefix = "rl-"

// defaultCmdTimeout bounds every docker CLI invocation unless the caller passes
// a shorter context.
const defaultCmdTimeout = 30 * time.Second

// DockerBin is the docker CLI path. Overridable in tests.
var DockerBin = "docker"

// Sandbox is a per-investigation Docker environment (spec Section 7.1).
//
// Network layout:
//   - NetworkName (rl-<id>) is created with --internal unless the target
//     opted in to outbound access (Options.AllowEgress, from target.yaml).
//     Every container joins it; on an internal network containers can reach
//     each other but have no route to the internet.
//   - IngressNetworkName (rl-<id>-ingress) is an ordinary bridge used only
//     by containers that publish a host port (the rl-lb entry port and the
//     toxiproxy admin port). Docker cannot publish ports from a container
//     attached only to an internal network, so those two containers join
//     both networks; published ports always bind to 127.0.0.1.
//
// Target containers therefore never sit on a network with a route out.
type Sandbox struct {
	InvestigationID    string
	NetworkName        string
	IngressNetworkName string
	Options            Options
}

// Options configures a sandbox.
type Options struct {
	// AllowEgress makes the main sandbox network a normal bridge, so target
	// containers can reach the internet. Off by default; only a target.yaml
	// opt-in (network.egress: true) should set it.
	AllowEgress bool
}

// New returns a Sandbox for investigation id invID with default options
// (no outbound internet). It does not create networks until Create is called.
func New(invID string) *Sandbox {
	return NewWithOptions(invID, Options{})
}

// NewWithOptions is New with explicit options.
func NewWithOptions(invID string, opts Options) *Sandbox {
	return &Sandbox{
		InvestigationID:    invID,
		NetworkName:        NamePrefix + invID,
		IngressNetworkName: NamePrefix + invID + "-ingress",
		Options:            opts,
	}
}

// Create creates the labeled sandbox network (internal unless AllowEgress).
// Idempotent: if the network already exists with the same investigation
// label it returns nil; if it exists unlabeled or labeled for a different
// investigation it returns an error. The ingress network is created lazily
// by the first Launch that publishes a port.
func (s *Sandbox) Create(ctx context.Context) error {
	return s.ensureNetwork(ctx, s.NetworkName, !s.Options.AllowEgress)
}

// NetworkCreateArgs returns the docker CLI args used to create the main
// sandbox network. Exposed for tests.
func (s *Sandbox) NetworkCreateArgs() []string {
	return s.networkCreateArgs(s.NetworkName, !s.Options.AllowEgress)
}

func (s *Sandbox) networkCreateArgs(name string, internal bool) []string {
	args := []string{"network", "create", "--driver", "bridge"}
	if internal {
		args = append(args, "--internal")
	}
	return append(args,
		"--label", fmt.Sprintf("%s=%s", LabelInvestigation, s.InvestigationID),
		"--label", fmt.Sprintf("%s=true", LabelManaged),
		name,
	)
}

func (s *Sandbox) ensureNetwork(ctx context.Context, name string, internal bool) error {
	existing, err := s.networkInvestigation(ctx, name)
	if err == nil {
		if existing == s.InvestigationID {
			return nil
		}
		return fmt.Errorf("network %s already exists with investigation=%q", name, existing)
	}
	if !errors.Is(err, errNotFound) {
		return err
	}
	_, err = runDocker(ctx, 0, s.networkCreateArgs(name, internal)...)
	return err
}

// networkInvestigation returns the investigation label on a network.
// Returns errNotFound if the network does not exist.
var errNotFound = errors.New("not found")

func (s *Sandbox) networkInvestigation(ctx context.Context, name string) (string, error) {
	out, err := runDocker(ctx, 0, "network", "inspect",
		"--format", fmt.Sprintf("{{ index .Labels %q }}", LabelInvestigation),
		name,
	)
	if err != nil {
		if strings.Contains(err.Error(), "No such network") || strings.Contains(err.Error(), "not found") {
			return "", errNotFound
		}
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// ReadinessCheck tells LaunchAndWait how to decide the container is up.
type ReadinessCheck struct {
	// Mode is "http" (exec a wget inside the container expecting 200), "tcp"
	// (exec nc -z inside the container), "host_tcp" (dial a published host
	// port from the host; required for images like toxiproxy that have no
	// shell), or "" (no check; return immediately after container start).
	Mode string
	// HTTPPath is the path for Mode=http; default "/".
	HTTPPath string
	// Port is the container port Redline health-probes. Required for http/tcp.
	// For host_tcp mode this is the HOST port.
	Port int
	// Timeout is the overall wait budget; default 30s.
	Timeout time.Duration
	// Interval between probes; default 250ms.
	Interval time.Duration
}

// LaunchSpec describes one container to run.
type LaunchSpec struct {
	// Name is appended to NamePrefix to form the container name. Must be unique
	// within the investigation.
	Name string
	// Image is the fully qualified image reference.
	Image string
	// Cmd overrides the image's default CMD (may be nil).
	Cmd []string
	// Env is NAME=value pairs.
	Env []string
	// Labels are extra labels; the sandbox labels are always added.
	Labels map[string]string
	// CPUs is the --cpus value (e.g. "2", "0.5"). Empty means unset.
	CPUs string
	// CpusetCPUs is the --cpuset-cpus value (e.g. "0-1"). Empty means unset.
	CpusetCPUs string
	// MemoryMB sets --memory in megabytes. Zero means unset.
	MemoryMB int
	// Ports publishes "hostPort:containerPort" pairs on 127.0.0.1 only
	// (hostPort may be empty for a random port: ":8080"). Keep this empty
	// for target containers; only Redline's own rl-lb entry and toxiproxy
	// admin publish. A container with Ports also joins the ingress bridge,
	// which has a route out, so never set Ports on a target container.
	Ports []string
	// Readiness is the health check.
	Readiness ReadinessCheck
	// NetworkAlias is an optional alias on the sandbox network; defaults to
	// LaunchSpec.Name (sans prefix).
	NetworkAlias string
	// Entrypoint overrides the image entrypoint.
	Entrypoint []string
}

// Container is a handle for a launched container.
type Container struct {
	// ID is the full docker container ID.
	ID string
	// Name is the container name including the NamePrefix.
	Name string
	// Alias is the hostname other sandbox containers can reach it at.
	Alias string
}

// Launch creates and starts a container inside the sandbox network. It does
// NOT wait for readiness; use LaunchAndWait for that.
func (s *Sandbox) Launch(ctx context.Context, spec LaunchSpec) (*Container, error) {
	if spec.Name == "" {
		return nil, errors.New("launch spec needs a name")
	}
	if spec.Image == "" {
		return nil, errors.New("launch spec needs an image")
	}
	name := NamePrefix + spec.Name
	alias := spec.NetworkAlias
	if alias == "" {
		alias = spec.Name
	}
	// Ingress containers start on the ingress bridge (so -p publishing works)
	// and are attached to the internal network before they start.
	ingress := len(spec.Ports) > 0
	primary := s.NetworkName
	if ingress {
		if err := s.ensureNetwork(ctx, s.IngressNetworkName, false); err != nil {
			return nil, err
		}
		primary = s.IngressNetworkName
	}
	args := []string{"create",
		"--name", name,
		"--network", primary,
		"--network-alias", alias,
		"--label", fmt.Sprintf("%s=%s", LabelInvestigation, s.InvestigationID),
		"--label", fmt.Sprintf("%s=true", LabelManaged),
	}
	for k, v := range spec.Labels {
		if k == LabelInvestigation || k == LabelManaged {
			continue
		}
		args = append(args, "--label", fmt.Sprintf("%s=%s", k, v))
	}
	if spec.CPUs != "" {
		args = append(args, "--cpus", spec.CPUs)
	}
	if spec.CpusetCPUs != "" {
		args = append(args, "--cpuset-cpus", spec.CpusetCPUs)
	}
	if spec.MemoryMB > 0 {
		args = append(args, "--memory", fmt.Sprintf("%dm", spec.MemoryMB))
	}
	for _, e := range spec.Env {
		args = append(args, "-e", e)
	}
	for _, p := range spec.Ports {
		// Bind to loopback only (hard constraint).
		args = append(args, "-p", "127.0.0.1:"+p)
	}
	if len(spec.Entrypoint) > 0 {
		args = append(args, "--entrypoint", spec.Entrypoint[0])
	}
	args = append(args, spec.Image)
	if len(spec.Entrypoint) > 1 {
		args = append(args, spec.Entrypoint[1:]...)
	}
	args = append(args, spec.Cmd...)
	out, err := runDocker(ctx, 0, args...)
	if err != nil {
		return nil, fmt.Errorf("docker create %s: %w", name, err)
	}
	id := strings.TrimSpace(out)
	if ingress {
		if _, err := runDocker(ctx, 0, "network", "connect", "--alias", alias, s.NetworkName, id); err != nil {
			_, _ = runDocker(context.Background(), 0, "rm", "-f", id)
			return nil, fmt.Errorf("connect %s to %s: %w", name, s.NetworkName, err)
		}
	}
	if _, err := runDocker(ctx, 0, "start", id); err != nil {
		_, _ = runDocker(context.Background(), 0, "rm", "-f", id)
		return nil, fmt.Errorf("docker start %s: %w", name, err)
	}
	return &Container{ID: id, Name: name, Alias: alias}, nil
}

// LaunchAndWait launches the container and blocks until the readiness check
// passes or the context/timeout expires. On readiness failure it removes the
// container and returns an error.
func (s *Sandbox) LaunchAndWait(ctx context.Context, spec LaunchSpec) (*Container, error) {
	c, err := s.Launch(ctx, spec)
	if err != nil {
		return nil, err
	}
	rc := spec.Readiness
	if rc.Mode == "" {
		return c, nil
	}
	if err := s.waitReady(ctx, c, rc); err != nil {
		// best-effort cleanup
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = runDocker(cleanupCtx, 0, "rm", "-f", c.ID)
		return nil, err
	}
	return c, nil
}

// Remove stops and removes a container the sandbox launched. Safe to call on
// unknown IDs; returns nil if the container is already gone.
func (s *Sandbox) Remove(ctx context.Context, c *Container) error {
	if c == nil || c.ID == "" {
		return nil
	}
	_, err := runDocker(ctx, 0, "rm", "-f", c.ID)
	if err != nil && strings.Contains(err.Error(), "No such container") {
		return nil
	}
	return err
}

// ContainerIP returns the IPv4 address of the container on the sandbox network.
func (s *Sandbox) ContainerIP(ctx context.Context, c *Container) (string, error) {
	out, err := runDocker(ctx, 0, "inspect",
		"--format", fmt.Sprintf("{{ (index .NetworkSettings.Networks %q).IPAddress }}", s.NetworkName),
		c.ID,
	)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// Exec runs a command inside a running container. Returns stdout+stderr.
func (s *Sandbox) Exec(ctx context.Context, c *Container, cmd []string) (string, error) {
	args := append([]string{"exec", c.ID}, cmd...)
	return runDocker(ctx, 0, args...)
}

// runDocker runs the docker CLI with a timeout. Zero timeout means use
// defaultCmdTimeout. The context further bounds the call.
func runDocker(ctx context.Context, timeout time.Duration, args ...string) (string, error) {
	if timeout == 0 {
		timeout = defaultCmdTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, DockerBin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return stdout.String(), ctx.Err()
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return stdout.String(), fmt.Errorf("docker %s: %s", strings.Join(args, " "), msg)
	}
	return stdout.String(), nil
}
