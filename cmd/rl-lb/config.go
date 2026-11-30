package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Policy is the upstream selection algorithm.
type Policy string

const (
	PolicyRoundRobin Policy = "round_robin"
	PolicyLeastConn  Policy = "least_conn"
	PolicyRandom     Policy = "random"
)

// OutlierEjection does passive ejection: after N consecutive failures from an
// upstream it is taken out of rotation for Duration.
type OutlierEjection struct {
	Enabled             bool          `json:"enabled"`
	ConsecutiveFailures int           `json:"consecutive_failures"`
	EjectionDuration    time.Duration `json:"ejection_duration"`
}

// ActiveHealth describes periodic health checks against each upstream.
type ActiveHealth struct {
	Enabled  bool          `json:"enabled"`
	Path     string        `json:"path"`
	Interval time.Duration `json:"interval"`
	Timeout  time.Duration `json:"timeout"`
	// HealthyThreshold is successes needed to un-eject.
	HealthyThreshold int `json:"healthy_threshold"`
}

// Retry controls retry-on-next-upstream behavior.
type Retry struct {
	Enabled    bool `json:"enabled"`
	MaxRetries int  `json:"max_retries"`
}

// Config is the full rl-lb configuration, reloadable via POST /config.
type Config struct {
	ListenAddr      string          `json:"listen_addr"`
	StatsAddr       string          `json:"stats_addr"`
	Upstreams       []string        `json:"upstreams"`
	Policy          Policy          `json:"policy"`
	UpstreamTimeout time.Duration   `json:"upstream_timeout"`
	OutlierEjection OutlierEjection `json:"outlier_ejection"`
	ActiveHealth    ActiveHealth    `json:"active_health"`
	Retry           Retry           `json:"retry"`
}

// durations arrive from JSON as either number-of-nanoseconds or Go duration
// strings. To make config files friendly we accept strings with units.
type configAlias Config

type configWire struct {
	ListenAddr      string            `json:"listen_addr"`
	StatsAddr       string            `json:"stats_addr"`
	Upstreams       []string          `json:"upstreams"`
	Policy          Policy            `json:"policy"`
	UpstreamTimeout string            `json:"upstream_timeout"`
	OutlierEjection outlierEjectWire  `json:"outlier_ejection"`
	ActiveHealth    activeHealthWire  `json:"active_health"`
	Retry           Retry             `json:"retry"`
}

type outlierEjectWire struct {
	Enabled             bool   `json:"enabled"`
	ConsecutiveFailures int    `json:"consecutive_failures"`
	EjectionDuration    string `json:"ejection_duration"`
}

type activeHealthWire struct {
	Enabled          bool   `json:"enabled"`
	Path             string `json:"path"`
	Interval         string `json:"interval"`
	Timeout          string `json:"timeout"`
	HealthyThreshold int    `json:"healthy_threshold"`
}

func parseDuration(s string, def time.Duration) (time.Duration, error) {
	if s == "" {
		return def, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("parse duration %q: %w", s, err)
	}
	return d, nil
}

// LoadConfig parses JSON bytes into a Config and validates required fields.
func LoadConfig(b []byte) (*Config, error) {
	var w configWire
	if err := json.Unmarshal(b, &w); err != nil {
		return nil, err
	}
	c := &Config{
		ListenAddr: w.ListenAddr,
		StatsAddr:  w.StatsAddr,
		Upstreams:  append([]string(nil), w.Upstreams...),
		Policy:     w.Policy,
		Retry:      w.Retry,
	}
	var err error
	if c.UpstreamTimeout, err = parseDuration(w.UpstreamTimeout, 5*time.Second); err != nil {
		return nil, err
	}
	c.OutlierEjection.Enabled = w.OutlierEjection.Enabled
	c.OutlierEjection.ConsecutiveFailures = w.OutlierEjection.ConsecutiveFailures
	if c.OutlierEjection.EjectionDuration, err = parseDuration(w.OutlierEjection.EjectionDuration, 10*time.Second); err != nil {
		return nil, err
	}
	c.ActiveHealth.Enabled = w.ActiveHealth.Enabled
	c.ActiveHealth.Path = w.ActiveHealth.Path
	c.ActiveHealth.HealthyThreshold = w.ActiveHealth.HealthyThreshold
	if c.ActiveHealth.Interval, err = parseDuration(w.ActiveHealth.Interval, 2*time.Second); err != nil {
		return nil, err
	}
	if c.ActiveHealth.Timeout, err = parseDuration(w.ActiveHealth.Timeout, 1*time.Second); err != nil {
		return nil, err
	}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return c, nil
}

// Validate applies defaults and checks required fields.
func (c *Config) Validate() error {
	if c.ListenAddr == "" {
		c.ListenAddr = ":8080"
	}
	if c.StatsAddr == "" {
		c.StatsAddr = ":9090"
	}
	if len(c.Upstreams) == 0 {
		return errors.New("config: at least one upstream required")
	}
	switch c.Policy {
	case "":
		c.Policy = PolicyRoundRobin
	case PolicyRoundRobin, PolicyLeastConn, PolicyRandom:
	default:
		return fmt.Errorf("config: unknown policy %q", c.Policy)
	}
	if c.UpstreamTimeout <= 0 {
		c.UpstreamTimeout = 5 * time.Second
	}
	if c.OutlierEjection.Enabled {
		if c.OutlierEjection.ConsecutiveFailures <= 0 {
			c.OutlierEjection.ConsecutiveFailures = 3
		}
		if c.OutlierEjection.EjectionDuration <= 0 {
			c.OutlierEjection.EjectionDuration = 10 * time.Second
		}
	}
	if c.ActiveHealth.Enabled {
		if c.ActiveHealth.Path == "" {
			c.ActiveHealth.Path = "/healthz"
		}
		if c.ActiveHealth.Interval <= 0 {
			c.ActiveHealth.Interval = 2 * time.Second
		}
		if c.ActiveHealth.Timeout <= 0 {
			c.ActiveHealth.Timeout = 1 * time.Second
		}
		if c.ActiveHealth.HealthyThreshold <= 0 {
			c.ActiveHealth.HealthyThreshold = 1
		}
	}
	if c.Retry.Enabled && c.Retry.MaxRetries <= 0 {
		c.Retry.MaxRetries = 1
	}
	return nil
}
