package main

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/Mohith26/redline/bench/harness"
)

// The engine fleet's rl-lb defaults must equal the zoo validation harness's,
// so a target calibrated there tips the same way under redline run.
func TestFleetLBDefaultsMatchZooHarness(t *testing.T) {
	rc := &runCtx{projectName: "rl-x", target: targetYAML{Entry: "api", Port: 8080, Replicas: 3, Traffic: targetTraffic{SLOMS: 500}}}
	var cfg struct {
		Policy  string `json:"policy"`
		Timeout string `json:"upstream_timeout"`
		Retry   struct {
			Enabled bool `json:"enabled"`
			Max     int  `json:"max_retries"`
		} `json:"retry"`
		Health struct {
			Enabled  bool   `json:"enabled"`
			Path     string `json:"path"`
			Interval string `json:"interval"`
			Timeout  string `json:"timeout"`
			Healthy  int    `json:"healthy_threshold"`
		} `json:"active_health"`
		Outlier struct {
			Enabled bool `json:"enabled"`
		} `json:"outlier_ejection"`
	}
	if err := json.Unmarshal(rc.lbConfig(""), &cfg); err != nil {
		t.Fatal(err)
	}
	z := harness.DefaultLB(500)
	if cfg.Policy != z.Policy || cfg.Timeout != fmt.Sprintf("%dms", z.UpstreamTimeoutMS) ||
		cfg.Retry.Enabled != (z.RetryMax > 0) || cfg.Retry.Max != z.RetryMax ||
		!cfg.Health.Enabled || cfg.Health.Path != "/healthz" ||
		cfg.Health.Interval != fmt.Sprintf("%dms", z.HealthIntervalMS) || cfg.Health.Timeout != fmt.Sprintf("%dms", z.HealthTimeoutMS) ||
		cfg.Health.Healthy != z.HealthyThreshold || cfg.Outlier.Enabled {
		t.Fatalf("engine rl-lb defaults %+v differ from the zoo harness %+v", cfg, z)
	}
	// target.yaml overrides.
	rc.target.LBPolicy, rc.target.LBUpstreamTimeoutMS = "round_robin", 800
	json.Unmarshal(rc.lbConfig(""), &cfg)
	if cfg.Policy != "round_robin" || cfg.Timeout != "800ms" {
		t.Fatalf("override not applied: %+v", cfg)
	}
	json.Unmarshal(rc.lbConfig("random"), &cfg)
	if cfg.Policy != "random" {
		t.Fatalf("explicit policy: %+v", cfg)
	}
}
