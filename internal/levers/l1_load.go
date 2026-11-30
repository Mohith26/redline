package levers

import "context"

// L1Load is the load lever (SPEC L1). Implemented by rl-load; this struct is
// only a typed config so planners and tests can validate values.
//
// Range: 0.25 to 4 times baseline RPS.
type L1Load struct {
	baseState
	// Multiplier is the factor to multiply the baseline RPS by during the
	// experiment. Must be in [0.25, 4].
	Multiplier float64
}

func (l *L1Load) ID() string   { return "L1" }
func (l *L1Load) Name() string { return "load" }

// Apply does nothing on the sandbox: rl-load reads the multiplier when it
// builds its traffic plan. We only validate the range.
func (l *L1Load) Apply(ctx context.Context, env *Env) error {
	if l.Multiplier < 0.25 || l.Multiplier > 4.0 {
		return &rangeErr{"L1.Multiplier", l.Multiplier, 0.25, 4.0}
	}
	return l.markApplied()
}

func (l *L1Load) Revert(ctx context.Context, env *Env) error {
	l.clearApplied()
	return nil
}
