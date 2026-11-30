# harness methods (stubs)

- `random.go` (M0): uniform random experiments over lever ranges.
- `sweep.go`  (M1): Latin hypercube over environment+trigger levers, then logistic refinement.
- `single.go` (M2): one LLM call plays all suspect classes.
- `team.go`   (M3): full role split, per Section 11.

Each file will export a `type Method` that returns `(plan []Experiment, error)` given a `ServiceMap` and a `Budget`.

Full implementation is W3.
