package levers

import "context"

// RouteWeight is one entry in a traffic mix.
type RouteWeight struct {
	Method string  `json:"method"`
	Path   string  `json:"path"`
	Weight float64 `json:"weight"`
}

// L10MixShift reweights the traffic mix (SPEC L10). This is a traffic-generator
// config, not a container action, so Apply only validates the mix.
type L10MixShift struct {
	baseState
	Mix []RouteWeight
}

func (l *L10MixShift) ID() string   { return "L10" }
func (l *L10MixShift) Name() string { return "mix_shift" }

func (l *L10MixShift) Apply(ctx context.Context, env *Env) error {
	if len(l.Mix) == 0 {
		return &rangeErr{"L10.Mix", 0, 1, 100}
	}
	sum := 0.0
	for _, m := range l.Mix {
		if m.Weight < 0 {
			return &rangeErr{"L10.Mix.Weight", m.Weight, 0, 1}
		}
		sum += m.Weight
	}
	if sum <= 0 {
		return &rangeErr{"L10.Mix sum", sum, 0.0001, 1.0}
	}
	return l.markApplied()
}

func (l *L10MixShift) Revert(ctx context.Context, env *Env) error {
	l.clearApplied()
	return nil
}
