// Package report generates finding headlines, repro scenarios, and the
// template-driven finding page (spec Section 4.3, 12.2).
//
// The LLM only writes connective prose in the mechanism paragraph; all numbers
// are inserted from data by code (constraint 7).
package report

import (
	"fmt"
	"strings"
)

// RedlineTuple is the measured edge point: minimum lever values producing a
// bad verdict. Order of keys is stable so headlines are deterministic.
type RedlineTuple struct {
	Target        string
	Load          float64 // multiplier of baseline
	CapacityLossN int
	CapacityMode  string // crash | hang
	DurationS     int
	CPUCores      int
	DepLatencyMS  float64
	DepErrorsPct  float64
	CacheFlush    bool
	RestartWave   int
	// Replicas is the entry replica count ("2 of 6 replicas"); 0 omits it.
	Replicas int
	// LoadSurge is true when Load is a trigger-window surge (the load-only
	// case); false means Load is the experiment load L held through recovery.
	LoadSurge      bool
	LBPolicy       string
	ClientRetryMax int // < 0 omits it
	// Optional safe neighbor: what survived at one step easier.
	SafeNote string
}

// Headline formats the redline sentence used on the finding page.
// Example: "mailgate collapses and does not recover when 2 of 6 gateway
// replicas hang for 20 s at 1.4x normal load on 8 cores."
func Headline(t RedlineTuple, verdict string) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s ", t.Target)
	switch verdict {
	case "METASTABLE", "METASTABLE_STUCK":
		sb.WriteString("collapses and does not recover")
	case "METASTABLE_LOAD_RECOVERABLE":
		sb.WriteString("collapses and recovers only after load drops")
	case "COLLAPSE_RECOVERED":
		sb.WriteString("collapses during the trigger window")
	case "CRASH_LOOP":
		sb.WriteString("restarts repeatedly without recovering")
	default:
		sb.WriteString("degrades under this trigger")
	}
	sb.WriteString(" when")
	first := true
	add := func(s string) {
		if first {
			sb.WriteString(" " + s)
			first = false
		} else {
			sb.WriteString(" and " + s)
		}
	}
	of := ""
	// Only say "N of M" when M is a plausible fleet size for the levers used.
	if t.Replicas > 0 && t.Replicas > t.CapacityLossN && t.Replicas > t.RestartWave {
		of = fmt.Sprintf(" of %d", t.Replicas)
	}
	if t.CapacityLossN > 0 {
		mode := t.CapacityMode
		if mode == "" {
			mode = "hang"
		}
		add(fmt.Sprintf("%d%s replicas %s for %d s", t.CapacityLossN, of, mode, t.DurationS))
	}
	if t.Load > 1.0 {
		if t.LoadSurge {
			if t.DurationS > 0 {
				add(fmt.Sprintf("load surges to %.2gx normal for %d s", t.Load, t.DurationS))
			} else {
				add(fmt.Sprintf("load surges to %.2gx normal", t.Load))
			}
		} else {
			add(fmt.Sprintf("load is %.2gx normal", t.Load))
		}
	}
	if t.DepLatencyMS > 0 {
		add(fmt.Sprintf("the %s dependency adds %.0f ms of latency", "upstream", t.DepLatencyMS))
	}
	if t.DepErrorsPct > 0 {
		add(fmt.Sprintf("the dependency errors at %.0f%%", t.DepErrorsPct))
	}
	if t.CacheFlush {
		add("the cache is flushed at t")
	}
	if t.RestartWave > 0 {
		add(fmt.Sprintf("%d%s replicas restart together", t.RestartWave, of))
	}
	if t.LBPolicy != "" {
		add("the load balancer uses " + strings.ReplaceAll(t.LBPolicy, "_", " "))
	}
	if t.ClientRetryMax > 0 {
		add(fmt.Sprintf("clients retry up to %d times", t.ClientRetryMax))
	}
	if t.CPUCores > 0 {
		add(fmt.Sprintf("the service runs on %d cores", t.CPUCores))
	}
	if first {
		// No trigger pieces; add a stub so the sentence stays grammatical.
		sb.WriteString(" the trigger fires")
	}
	sb.WriteString(".")
	if t.SafeNote != "" {
		sb.WriteString(" ")
		sb.WriteString(t.SafeNote)
	}
	return sb.String()
}

// SafeNeighbor renders the "safe at" sidenote. Example: "On 2 cores it
// survives up to 2.1x." The caller provides which lever to anchor on.
func SafeNeighbor(lever string, safeValue float64, unit string) string {
	return fmt.Sprintf("On %s %s%.2g it survives.", lever, "", safeValue) + " (" + unit + ")"
}
