package main

import (
	"testing"
	"time"
)

func TestLoadConfigDefaults(t *testing.T) {
	js := []byte(`{"upstreams":["http://a:80","http://b:80"]}`)
	cfg, err := LoadConfig(js)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Policy != PolicyRoundRobin {
		t.Fatalf("policy = %q, want round_robin", cfg.Policy)
	}
	if cfg.ListenAddr != ":8080" {
		t.Fatalf("listen_addr = %q, want :8080", cfg.ListenAddr)
	}
	if cfg.UpstreamTimeout != 5*time.Second {
		t.Fatalf("upstream_timeout = %s, want 5s", cfg.UpstreamTimeout)
	}
}

func TestLoadConfigDurationStrings(t *testing.T) {
	js := []byte(`{"upstreams":["http://a:80"],"upstream_timeout":"750ms","outlier_ejection":{"enabled":true,"consecutive_failures":2,"ejection_duration":"3s"}}`)
	cfg, err := LoadConfig(js)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.UpstreamTimeout != 750*time.Millisecond {
		t.Fatalf("timeout = %s", cfg.UpstreamTimeout)
	}
	if cfg.OutlierEjection.EjectionDuration != 3*time.Second {
		t.Fatalf("ejection = %s", cfg.OutlierEjection.EjectionDuration)
	}
}

func TestLoadConfigUnknownPolicy(t *testing.T) {
	js := []byte(`{"upstreams":["http://a:80"],"policy":"magic"}`)
	if _, err := LoadConfig(js); err == nil {
		t.Fatal("expected error for unknown policy")
	}
}

func TestLoadConfigRequiresUpstreams(t *testing.T) {
	if _, err := LoadConfig([]byte(`{}`)); err == nil {
		t.Fatal("expected error when upstreams missing")
	}
}
