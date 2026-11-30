package levers

import "fmt"

// rangeErr is returned when a lever config value is outside the typed range
// documented in SPEC Section 7.3.
type rangeErr struct {
	Field string
	Got   any
	Min   any
	Max   any
}

func (e *rangeErr) Error() string {
	return fmt.Sprintf("%s out of range: got %v, want [%v, %v]", e.Field, e.Got, e.Min, e.Max)
}
