package main

import (
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mohith26/redline/internal/judge"
	"github.com/Mohith26/redline/internal/types"
)

func writeRecs(t *testing.T, recs [][5]int64) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "x.rec")
	var b []byte
	for _, r := range recs { // sched_ns, start_ns, end_ns, lag_us, attempts
		buf := make([]byte, 42)
		binary.LittleEndian.PutUint64(buf[4:12], uint64(r[0]))
		binary.LittleEndian.PutUint64(buf[12:20], uint64(r[1]))
		binary.LittleEndian.PutUint64(buf[20:28], uint64(r[2]))
		binary.LittleEndian.PutUint32(buf[32:36], uint32(r[3]))
		buf[38] = byte(r[4])
		b = append(b, buf...)
	}
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestEnrichFromRecordsLagAndRetries(t *testing.T) {
	const s = int64(1e9)
	// Second 0: 4 arrivals (interarrival 250 ms); one started 300 ms late.
	// Second 1: one request with 3 attempts spanning 1.1 s .. 3.9 s.
	p := writeRecs(t, [][5]int64{
		{0, 0, s / 10, 0, 1},
		{s / 4, s / 4, s / 2, 0, 1},
		{s / 2, s/2 + 3*s/10, s, 300000, 1},
		{3 * s / 4, 3 * s / 4, s, 0, 1},
		{s + s/10, s + s/10, 3*s + 9*s/10, 0, 3},
	})
	ticks := make([]judge.Tick, 5)
	enrichFromRecords(ticks, p)
	if ticks[0].ScheduleLagPct != 0.25 {
		t.Fatalf("lag second 0 = %v want 0.25", ticks[0].ScheduleLagPct)
	}
	if ticks[1].ScheduleLagPct != 0 {
		t.Fatalf("lag second 1 = %v", ticks[1].ScheduleLagPct)
	}
	if ticks[2].RetriesInFly != 1 || ticks[3].RetriesInFly != 1 || ticks[0].RetriesInFly != 0 {
		t.Fatalf("retries: %+v", ticks)
	}
}

func TestPhasePlanFastScalesSpec(t *testing.T) {
	rc := &runCtx{profile: "fast"}
	ph := rc.phasePlan(30)
	// The trigger duration is a lever value and is never scaled.
	if ph.Warmup != 12 || ph.Baseline != 12 || ph.Vulnerable != 12 || ph.Trigger != 30 || ph.Recovery != 48 || ph.RecoveryTail != 12 {
		t.Fatalf("fast phases: %+v", ph)
	}
	rc.profile = "standard"
	ph = rc.phasePlan(20)
	if ph.Recovery != 80 || ph.Trigger != 20 || ph.HystLow != 30 || ph.HystBack != 60 {
		t.Fatalf("standard phases: %+v", ph)
	}
}

// The answer key never reaches the worktree or an agent prompt.
func TestAnswerKeyNeverCopiedOrShown(t *testing.T) {
	src := t.TempDir()
	os.MkdirAll(filepath.Join(src, "src"), 0o755)
	os.WriteFile(filepath.Join(src, "src", "main.go"), []byte("package main\n"), 0o644)
	os.WriteFile(filepath.Join(src, "truth"+".yaml"), []byte("bug_class: x\n"), 0o644)
	os.WriteFile(filepath.Join(src, "CALIBRATION.md"), []byte("notes\n"), 0o644)
	dst := filepath.Join(t.TempDir(), "wt")
	if err := copyDir(src, dst); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"truth" + ".yaml", "CALIBRATION.md"} {
		if _, err := os.Stat(filepath.Join(dst, f)); err == nil {
			t.Fatalf("%s copied into worktree", f)
		}
	}
	ex, err := fileExcerpts(src, []string{"truth" + ".yaml", "src/main.go"})
	if err != nil || strings.Contains(ex, "bug_class") {
		t.Fatalf("answer key leaked into excerpts: %q %v", ex, err)
	}
	if _, err := readLine(filepath.Join(src, "truth"+".yaml"), 1); err == nil {
		t.Fatal("readLine must refuse the answer key")
	}
}

// The generated overrides must be valid compose on top of a real target.
func TestOverridesRenderWithDockerCompose(t *testing.T) {
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker not on PATH")
	}
	ty, err := readTargetYAML("../../bench/targets/retrystorm/target.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, reps := range []int{1, 6} {
		ty.Replicas = reps
		rc := &runCtx{invID: "inv_test", projectName: "rl-inv_test", runsDir: t.TempDir(), target: ty,
			composeFile: "../../bench/targets/retrystorm/compose.yaml"}
		var ov string
		if reps > 1 {
			ov, err = rc.writeFleetOverride()
		} else {
			ov, err = rc.writeSingleOverride()
		}
		if err != nil {
			t.Fatal(err)
		}
		rc.composeOverride = ov
		out, err := exec.Command("docker", rc.composeArgs("config")...).CombinedOutput()
		if err != nil {
			t.Fatalf("replicas=%d compose config: %v\n%s", reps, err, out)
		}
		if !strings.Contains(string(out), "internal: true") {
			t.Fatalf("replicas=%d: network is not internal:\n%s", reps, out)
		}
	}
}

func TestExperimentLoadRule(t *testing.T) {
	ty := targetYAML{Entry: "api", Replicas: 6}
	surgeOnly := types.Hypothesis{Trigger: types.Trigger{Load: 1.6, DurationS: 30}}
	if L, s := experimentLoad(surgeOnly, leversFromHypothesis(surgeOnly, ty), nil); L != 1 || s != 1.6 {
		t.Fatalf("load-only trigger: L=%v surge=%v, want 1 and 1.6", L, s)
	}
	held := types.Hypothesis{Trigger: types.Trigger{Load: 1.5, DurationS: 20, CapacityLoss: &types.CapacityLoss{N: 2, Mode: "hang"}}}
	if L, s := experimentLoad(held, leversFromHypothesis(held, ty), nil); L != 1.5 || s != 1 {
		t.Fatalf("capacity-loss trigger: L=%v surge=%v, want 1.5 held and no surge", L, s)
	}
	noLoad := types.Hypothesis{Trigger: types.Trigger{DurationS: 20, RestartWave: 1}}
	if L, s := experimentLoad(noLoad, leversFromHypothesis(noLoad, ty), nil); L != 1 || s != 1 {
		t.Fatalf("restart without load: L=%v surge=%v", L, s)
	}
}

func TestPlannerCompletesOnlyUnsetLevers(t *testing.T) {
	rc := &runCtx{target: targetYAML{Entry: "api", Replicas: 6}}
	rc.ncpu = 8
	// No fleet: space() has no replicas, so only cores/load can be filled.
	h := types.Hypothesis{Class: "retry_timeout", Trigger: types.Trigger{Load: 1.2, DurationS: 20}}
	got, added := rc.completeLevers(h)
	if got.Trigger.Load != 1.6 || len(added) == 0 {
		t.Fatalf("retry_timeout: %+v %v", got.Trigger, added)
	}
	set := types.Hypothesis{Class: "retry_timeout", Trigger: types.Trigger{Load: 1.8, DurationS: 30}}
	got, added = rc.completeLevers(set)
	if got.Trigger.Load != 1.8 || len(added) != 0 {
		t.Fatalf("agent-set load overridden: %+v %v", got.Trigger, added)
	}
}

func TestHostLoadReadable(t *testing.T) {
	if l := hostLoad1(); l < 0 {
		t.Skip("uptime not readable here")
	}
}
