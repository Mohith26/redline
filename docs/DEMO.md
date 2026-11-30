<!-- inputs: demo_minutes=3, t0_s=0, t_topology_s=20, t_board_s=40, t_fastforward_s=100, t_edge_s=35, t_fix_s=10, t_bench_s=2 -->

# Redline 3-Minute Demo Script

A walkthrough for the interview. Numbers shown here come from the bench results after a full run; see results/S1.json. For now these are templates with no numbers.

## Script

- 0:00  Paste `bench/targets/mailgate` into the input. "This is a toy mail gateway with the same failure shape Microsoft described in its Nov 12 report."
- 0:20  Topology appears, traffic flows, goodput steady.
- 0:40  Case Board fills: show the lock card with its code line (gateway/session.go).
- 1:00  Fast-forward through testing (recorded): the lock card turns Confirmed. Collapse replay shows the goodput staying flat after the trigger band ends.
- 1:40  Edge map: note the core-count effect (template; real numbers come from results/S4.json).
- 2:10  Fix diff and overlay of the fixed run recovering.
- 2:35  Bench page: how often each method found planted bugs and what it cost. Close with what the agents did and did not add (results/S1.json).

## Notes

- Target is a toy with the same shape as Microsoft's described system, not a reproduction of their systems.
- All numbers in a live demo must be sourced from results/*.json. If no run has produced them yet, say "template" and move on.
