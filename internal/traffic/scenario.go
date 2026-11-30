package traffic

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"time"
)

// scenarioJSON is the on-disk shape. Durations are strings (go time.Duration
// format, e.g. "30s"). This keeps the public Scenario struct ergonomic while
// giving JSON a readable format.
type scenarioJSON struct {
	Target       string           `json:"target"`
	Duration     string           `json:"duration"`
	Warmup       string           `json:"warmup,omitempty"`
	Rate         rateScheduleJSON `json:"rate"`
	Mix          Mix              `json:"mix"`
	ClientRetry  ClientRetry      `json:"client_retry"`
	SLOMs        int              `json:"slo_ms"`
	ArrivalSeed  uint64           `json:"arrival_seed,omitempty"`
	TemplateSeed uint64           `json:"template_seed,omitempty"`
	Users        int              `json:"users,omitempty"`
	Words        []string         `json:"words,omitempty"`
	ControlAddr  string           `json:"control_addr,omitempty"`
}

type rateScheduleJSON struct {
	Kind     string  `json:"kind"`
	Start    float64 `json:"start"`
	End      float64 `json:"end,omitempty"`
	Duration string  `json:"duration,omitempty"`
}

// ParseScenario reads a JSON scenario file from disk.
func ParseScenario(path string) (*Scenario, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read scenario %q: %w", path, err)
	}
	return ParseScenarioBytes(b)
}

// ParseScenarioBytes parses a JSON scenario from memory.
// // comments to end-of-line are allowed outside of strings so scenario files
// can be annotated without a YAML dependency.
func ParseScenarioBytes(b []byte) (*Scenario, error) {
	cleaned := stripLineComments(b)
	var sj scenarioJSON
	dec := json.NewDecoder(bytes.NewReader(cleaned))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&sj); err != nil {
		return nil, fmt.Errorf("decode scenario: %w", err)
	}
	s := &Scenario{
		Target:       sj.Target,
		Mix:          sj.Mix,
		ClientRetry:  sj.ClientRetry,
		SLOMs:        sj.SLOMs,
		ArrivalSeed:  sj.ArrivalSeed,
		TemplateSeed: sj.TemplateSeed,
		Users:        sj.Users,
		Words:        sj.Words,
		ControlAddr:  sj.ControlAddr,
	}
	var err error
	if sj.Duration != "" {
		s.Duration, err = time.ParseDuration(sj.Duration)
		if err != nil {
			return nil, fmt.Errorf("parse duration %q: %w", sj.Duration, err)
		}
	}
	if sj.Warmup != "" {
		s.Warmup, err = time.ParseDuration(sj.Warmup)
		if err != nil {
			return nil, fmt.Errorf("parse warmup %q: %w", sj.Warmup, err)
		}
	}
	s.Rate.Kind = sj.Rate.Kind
	s.Rate.Start = sj.Rate.Start
	s.Rate.End = sj.Rate.End
	if sj.Rate.Duration != "" {
		s.Rate.Duration, err = time.ParseDuration(sj.Rate.Duration)
		if err != nil {
			return nil, fmt.Errorf("parse rate.duration %q: %w", sj.Rate.Duration, err)
		}
	}
	if err := s.Validate(); err != nil {
		return nil, err
	}
	return s, nil
}

// stripLineComments removes // to end-of-line comments outside of JSON strings.
func stripLineComments(b []byte) []byte {
	out := make([]byte, 0, len(b))
	i := 0
	inStr := false
	for i < len(b) {
		ch := b[i]
		if inStr {
			if ch == '\\' && i+1 < len(b) {
				out = append(out, ch, b[i+1])
				i += 2
				continue
			}
			if ch == '"' {
				inStr = false
			}
			out = append(out, ch)
			i++
			continue
		}
		if ch == '"' {
			inStr = true
			out = append(out, ch)
			i++
			continue
		}
		if ch == '/' && i+1 < len(b) && b[i+1] == '/' {
			for i < len(b) && b[i] != '\n' {
				i++
			}
			continue
		}
		out = append(out, ch)
		i++
	}
	return out
}
