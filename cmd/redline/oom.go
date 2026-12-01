// oom.go reports out-of-memory kills of investigation containers so a trial
// whose load balancer, toxiproxy, or target died of OOM can be marked
// invalid (infrastructure) or attributed (target), instead of read blindly
// as a collapse.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// oomEvent is one docker "oom" event for a container of this investigation.
type oomEvent struct {
	AtUnix    int64  `json:"at_unix"`
	Container string `json:"container"`
	Service   string `json:"service"`
	// Infra is true for Redline's own containers (rl-lb, ingress,
	// toxiproxy): a trial with an infra OOM is invalid, not a finding.
	Infra bool `json:"infra"`
}

// infraService reports whether a compose service is Redline infrastructure.
func infraService(svc string) bool {
	return svc == "rl-lb" || svc == "rl-ingress" || svc == toxiproxyService
}

// oomEvents lists OOM events between since and until for containers labeled
// with this investigation (docker events, bounded by until).
func (rc *runCtx) oomEvents(ctx context.Context, since, until time.Time) ([]oomEvent, error) {
	out, err := runCmdOut(ctx, "docker", []string{"events",
		"--since", fmt.Sprint(since.Unix()), "--until", fmt.Sprint(until.Unix() + 1),
		"--filter", "type=container", "--filter", "event=oom",
		"--filter", "label=redline.investigation=" + rc.invID,
		"--format", "{{json .}}"}, 30*time.Second)
	if err != nil {
		return nil, err
	}
	return parseOOMEvents(out), nil
}

func parseOOMEvents(out string) []oomEvent {
	var evs []oomEvent
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var e struct {
			Time  int64 `json:"time"`
			Actor struct {
				Attributes map[string]string `json:"Attributes"`
			} `json:"Actor"`
		}
		if json.Unmarshal([]byte(line), &e) != nil {
			continue
		}
		svc := e.Actor.Attributes["com.docker.compose.service"]
		evs = append(evs, oomEvent{AtUnix: e.Time, Container: e.Actor.Attributes["name"], Service: svc, Infra: infraService(svc)})
	}
	return evs
}
