// Package types holds the Go struct mirrors of the Redline artifact schemas.
// Schemas (source of truth) live in /schemas; these structs are for Go call
// sites. Keep field names in JSON tags identical to the schema.
package types

import "time"

// Target identifies what Redline will investigate.
type Target struct {
	Kind   string `json:"kind"`
	Ref    string `json:"ref"`
	Commit string `json:"commit,omitempty"`
	Subdir string `json:"subdir,omitempty"`
}

// Budget caps an investigation's resource use.
type Budget struct {
	Runs      int     `json:"runs"`
	LLMTokens int     `json:"llm_tokens"`
	LLMUSD    float64 `json:"llm_usd"`
}

// Lease records the current orchestrator holder.
type Lease struct {
	Holder    string    `json:"holder"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Investigation is one Redline run.
type Investigation struct {
	ID        string    `json:"id"`
	Target    Target    `json:"target"`
	Profile   string    `json:"profile"`
	Seed      int64     `json:"seed"`
	Budget    Budget    `json:"budget"`
	State     string    `json:"state"`
	CreatedAt time.Time `json:"created_at"`
	Lease     *Lease    `json:"lease,omitempty"`
}

// Knob is a durability-relevant code finding from deterministic extraction.
type Knob struct {
	Kind     string  `json:"kind"`
	Name     string  `json:"name"`
	Scope    string  `json:"scope,omitempty"`
	ValueMS  float64 `json:"value_ms,omitempty"`
	Value    any     `json:"value,omitempty"`
	Evidence string  `json:"evidence"`
}

// Service in the ServiceMap.
type Service struct {
	Name     string `json:"name"`
	Replicas int    `json:"replicas"`
	Port     int    `json:"port"`
	Lang     string `json:"lang"`
	Entry    bool   `json:"entry,omitempty"`
	Knobs    []Knob `json:"knobs,omitempty"`
}

// Edge between two services.
type Edge struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Proto string `json:"proto"`
}

// Route on a service.
type Route struct {
	Service  string `json:"service"`
	Method   string `json:"method"`
	Path     string `json:"path"`
	Evidence string `json:"evidence,omitempty"`
}

// ServiceMap is the deterministic+LLM-enriched topology plus knobs.
type ServiceMap struct {
	Services []Service `json:"services"`
	Edges    []Edge    `json:"edges"`
	Routes   []Route   `json:"routes"`
}

// EvidenceRef is a file+line+quote pointer into the target source.
type EvidenceRef struct {
	File  string `json:"file"`
	Line  int    `json:"line"`
	Quote string `json:"quote"`
}

// ClientRetry holds retry policy.
type ClientRetry struct {
	Max       int    `json:"max"`
	Backoff   string `json:"backoff"`
	TimeoutMS int    `json:"timeout_ms"`
}

// HypEnv is the environment slice of a Hypothesis.
type HypEnv struct {
	CPUCores    []int        `json:"cpu_cores,omitempty"`
	MemoryMB    int          `json:"memory_mb,omitempty"`
	ClientRetry *ClientRetry `json:"client_retry,omitempty"`
	LBPolicy    string       `json:"lb_policy,omitempty"`
}

// CapacityLoss sub-trigger.
type CapacityLoss struct {
	N    int    `json:"n"`
	Mode string `json:"mode"`
}

// Trigger is the applied-for-T window of a Hypothesis.
type Trigger struct {
	Load          float64       `json:"load,omitempty"`
	CapacityLoss  *CapacityLoss `json:"capacity_loss,omitempty"`
	DepLatencyMS  int           `json:"dep_latency_ms,omitempty"`
	DepErrorsPct  float64       `json:"dep_errors_pct,omitempty"`
	PartitionEdge string        `json:"partition_edge,omitempty"`
	CacheFlush    bool          `json:"cache_flush,omitempty"`
	RestartWave   int           `json:"restart_wave,omitempty"`
	MixShift      any           `json:"mix_shift,omitempty"`
	DurationS     int           `json:"duration_s"`
}

// Hypothesis is one suspect card.
type Hypothesis struct {
	ID               string        `json:"id"`
	Author           string        `json:"author"`
	Class            string        `json:"class"`
	Mechanism        string        `json:"mechanism"`
	Evidence         []EvidenceRef `json:"evidence"`
	Env              HypEnv        `json:"env"`
	Trigger          Trigger       `json:"trigger"`
	PredictedVerdict string        `json:"predicted_verdict"`
	Signals          []string      `json:"signals"`
	Falsifier        string        `json:"falsifier"`
	Prior            float64       `json:"prior"`
}
