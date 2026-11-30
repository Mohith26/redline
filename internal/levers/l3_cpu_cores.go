package levers

import (
	"context"
	"fmt"
)

// L3CPUCores sets CPU allocation for every replica of a service. SPEC L3.
//
// Per phase0.md the implementation is `docker update --cpus N --cpuset-cpus
// 0-(N-1)` on each container; Go 1.25+ container-aware runtime picks the
// correct GOMAXPROCS automatically. A restart is NOT strictly required for
// `docker update`, but the spec prefers restart to ensure the runtime re-reads
// the cgroup. We opt for `docker update` because it is fast and sufficient on
// Go 1.26 (confirmed in phase0 step 2).
//
// Range: 1, 2, 4, 8.
type L3CPUCores struct {
	baseState
	Service string
	Cores   int

	// snapshot of prior (cpus, cpuset) strings per container, for Revert.
	prior map[string]cpuSetting
}

type cpuSetting struct {
	cpus    string
	cpuset  string
}

func (l *L3CPUCores) ID() string   { return "L3" }
func (l *L3CPUCores) Name() string { return "cpu_cores" }

func (l *L3CPUCores) Apply(ctx context.Context, env *Env) error {
	if l.Service == "" {
		return fmt.Errorf("L3: Service required")
	}
	switch l.Cores {
	case 1, 2, 4, 8:
	default:
		return &rangeErr{"L3.Cores", l.Cores, "{1,2,4,8}", "{1,2,4,8}"}
	}
	cs, err := requireService(env, l.Service)
	if err != nil {
		return err
	}
	l.prior = map[string]cpuSetting{}
	for _, c := range cs {
		// Record current limits for revert.
		cpus, _ := runDocker(ctx, "inspect", "--format", "{{ .HostConfig.NanoCpus }}", c.ID)
		cpuset, _ := runDocker(ctx, "inspect", "--format", "{{ .HostConfig.CpusetCpus }}", c.ID)
		l.prior[c.ID] = cpuSetting{cpus: cpus, cpuset: cpuset}
		cpuset = fmt.Sprintf("0-%d", l.Cores-1)
		if _, err := runDocker(ctx, "update",
			"--cpus", fmt.Sprintf("%d", l.Cores),
			"--cpuset-cpus", cpuset,
			c.ID,
		); err != nil {
			return fmt.Errorf("L3 update %s: %w", c.Name, err)
		}
	}
	return l.markApplied()
}

func (l *L3CPUCores) Revert(ctx context.Context, env *Env) error {
	if !l.clearApplied() {
		return nil
	}
	// Reset: docker update --cpus 0 --cpuset-cpus ""
	for id := range l.prior {
		_, _ = runDocker(ctx, "update", "--cpus", "0", id)
		_, _ = runDocker(ctx, "update", "--cpuset-cpus", "", id)
	}
	l.prior = nil
	return nil
}
