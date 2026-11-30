package main

import (
	"encoding/json"
	"os"
)

// aggTick and readAggJSON are kept for cmd/redline/check.go (owned by the
// infra workstream), which reads rl-load agg-json files directly.
type aggTick struct {
	OfferedRPS      float64 `json:"offered_rps"`
	CompletedRPS    float64 `json:"completed_rps"`
	Goodput2xxInSLO float64 `json:"goodput_2xx_within_slo"`
	P99MS           float64 `json:"p99_ms"`
	ScheduleLagPct  float64 `json:"schedule_lag_pct"`
}

func readAggJSON(path string) ([]aggTick, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []aggTick
	dec := json.NewDecoder(f)
	for dec.More() {
		var t aggTick
		if err := dec.Decode(&t); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, nil
}
