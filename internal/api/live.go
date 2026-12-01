package api

// live.go streams an investigation over Server-Sent Events.
//
// Two modes, same event vocabulary:
//   - live: the investigation is still running. We poll its directory
//     (state.db events, agg-*.jsonl files) every 300 ms and push whatever
//     `redline run` has written since the last poll.
//   - recorded: the investigation finished. We replay its recorded timeline
//     (phase events and per-second agg rows, each at its recorded time),
//     compressed by ?speed= (default 20). Elapsed times in the payloads are
//     the recorded ones, so the UI clock stays truthful.
//
// Events: mode, investigation, topology, cards, phase, run, frame, done.

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Mohith26/redline/internal/replay"
)

type phaseMsg struct {
	Name string  `json:"name"`
	Kind string  `json:"kind"`
	At   string  `json:"at"`
	T    float64 `json:"t"`
}

type frameMsg struct {
	Run     string       `json:"run"`
	I       int          `json:"i"`
	T       float64      `json:"t"`
	Goodput float64      `json:"goodput"`
	Offered float64      `json:"offered_rps"`
	P99MS   float64      `json:"p99_ms"`
	Frame   replay.Frame `json:"frame"`
}

func (s *Server) handleLive(w http.ResponseWriter, r *http.Request) {
	s.stream(w, r, strings.TrimPrefix(r.URL.Path, "/api/live/"))
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("inv")
	if id == "" {
		writeErr(w, http.StatusBadRequest, "missing ?inv=")
		return
	}
	s.stream(w, r, id)
}

func (s *Server) stream(w http.ResponseWriter, r *http.Request, id string) {
	inv, err := s.loadByID(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "no investigation "+id)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "streaming not supported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	speed := 20.0
	if v, err := strconv.ParseFloat(r.URL.Query().Get("speed"), 64); err == nil && v > 0 && v <= 1000 {
		speed = v
	}
	if inv.Done {
		_ = writeSSE(w, flusher, "mode", map[string]any{"mode": "recorded", "speed": speed})
		s.streamRecorded(w, flusher, r, inv, speed)
		return
	}
	_ = writeSSE(w, flusher, "mode", map[string]any{"mode": "live"})
	s.streamLive(w, flusher, r, inv.dir)
}

type tlItem struct {
	at    time.Time
	event string
	data  any
}

func (s *Server) streamRecorded(w http.ResponseWriter, f http.Flusher, r *http.Request, inv *Investigation, speed float64) {
	ctx := r.Context()
	_ = writeSSE(w, f, "investigation", inv)
	if top, err := replay.TopologyFromRunDir(inv.dir); err == nil {
		_ = writeSSE(w, f, "topology", liveTopology(inv, top))
	}
	_ = writeSSE(w, f, "cards", caseBoard(inv))

	var items []tlItem
	_, events := readDB(inv.dir)
	for _, e := range events {
		items = append(items, tlItem{at: e.At, event: "phase", data: phaseMsg{
			Name: e.Step, Kind: e.Kind, At: e.At.UTC().Format(time.RFC3339Nano), T: e.At.Sub(inv.created).Seconds()}})
	}
	top, _ := replay.TopologyFromRunDir(inv.dir)
	top = liveTopology(inv, top)
	slo := targetSLO(inv.dir)
	for _, ri := range inv.Runs {
		if ri.trial != nil {
			b, err := trialBundle(inv, &ri, top)
			if err != nil {
				continue
			}
			items = append(items, tlItem{at: ri.started, event: "run", data: ri})
			base := ri.loadT0
			for i, tk := range ri.trial.Ticks {
				at := base.Add(time.Duration(i) * time.Second)
				items = append(items, tlItem{at: at, event: "frame", data: frameMsg{
					Run: ri.ID, I: i, T: at.Sub(inv.created).Seconds(), Goodput: b.Goodput[i][1],
					Offered: tk.OfferedRPS, P99MS: tk.P99MS, Frame: b.Frames[i]}})
			}
			continue
		}
		rows, err := replay.ReadAgg(ri.path)
		if err != nil {
			continue
		}
		items = append(items, tlItem{at: ri.started, event: "run", data: ri})
		b := replay.BuildFromAgg(top, rows, replay.BuildOptions{RunID: ri.ID, SLOMS: slo, BaselineRPS: inv.BaselineRPS})
		for i, row := range rows {
			at := ri.started.Add(time.Duration(i) * time.Second)
			items = append(items, tlItem{at: at, event: "frame", data: frameMsg{
				Run: ri.ID, I: i, T: at.Sub(inv.created).Seconds(), Goodput: b.Goodput[i][1],
				Offered: row.OfferedRPS, P99MS: row.P99MS, Frame: b.Frames[i]}})
		}
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].at.Before(items[j].at) })
	deadline := time.Now().Add(30 * time.Minute)
	var prev time.Time
	for _, it := range items {
		if !prev.IsZero() {
			gap := time.Duration(float64(it.at.Sub(prev)) / speed)
			if gap > 1200*time.Millisecond {
				gap = 1200 * time.Millisecond // compress idle stretches (builds, LLM calls)
			}
			if gap > 0 {
				select {
				case <-ctx.Done():
					return
				case <-time.After(gap):
				}
			}
		}
		prev = it.at
		if time.Now().After(deadline) || writeSSE(w, f, it.event, it.data) != nil {
			return
		}
	}
	_ = writeSSE(w, f, "done", map[string]any{"id": inv.ID, "state": inv.State})
}

// streamLive tails a running investigation directory.
func (s *Server) streamLive(w http.ResponseWriter, f http.Flusher, r *http.Request, dir string) {
	ctx := r.Context()
	deadline := time.Now().Add(3 * time.Hour)
	var lastEventID int64
	sentRows := map[string]int{}
	trialSent := map[string]bool{}
	topoSent := ""
	cardsSent := ""
	invSent := ""
	quietAfterDone := 0
	tick := time.NewTicker(300 * time.Millisecond)
	defer tick.Stop()
	for {
		inv, err := loadInvestigation(dir)
		if err != nil {
			return
		}
		if b, _ := json.Marshal(map[string]any{"s": inv.State, "p": inv.Phases, "n": len(inv.Runs), "h": inv.Headline}); string(b) != invSent {
			invSent = string(b)
			_ = writeSSE(w, f, "investigation", inv)
		}
		top, terr := replay.TopologyFromRunDir(dir)
		if terr == nil {
			top = liveTopology(inv, top)
			if b, _ := json.Marshal(top); string(b) != topoSent {
				topoSent = string(b)
				_ = writeSSE(w, f, "topology", top)
			}
		}
		if b, _ := json.Marshal(caseBoard(inv)); string(b) != cardsSent {
			cardsSent = string(b)
			_ = writeSSE(w, f, "cards", json.RawMessage(b))
		}
		_, events := readDB(dir)
		for _, e := range events {
			if e.ID <= lastEventID {
				continue
			}
			lastEventID = e.ID
			if err := writeSSE(w, f, "phase", phaseMsg{Name: e.Step, Kind: e.Kind,
				At: e.At.UTC().Format(time.RFC3339Nano), T: e.At.Sub(inv.created).Seconds()}); err != nil {
				return
			}
		}
		newRows := 0
		slo := targetSLO(dir)
		for _, ri := range inv.Runs {
			rows, err := replay.ReadAgg(ri.path)
			if err != nil {
				continue
			}
			sent, seen := sentRows[ri.ID]
			if !seen {
				_ = writeSSE(w, f, "run", ri)
			}
			// A trial's record (verdict, lever timing) lands when it ends.
			if ri.Trial != nil && ri.Trial.Complete && !trialSent[ri.ID] {
				trialSent[ri.ID] = true
				if seen {
					_ = writeSSE(w, f, "run", ri)
				}
			}
			if len(rows) <= sent {
				sentRows[ri.ID] = sent
				continue
			}
			b := replay.BuildFromAgg(top, rows, replay.BuildOptions{RunID: ri.ID, SLOMS: slo, BaselineRPS: inv.BaselineRPS})
			for i := sent; i < len(rows); i++ {
				if err := writeSSE(w, f, "frame", frameMsg{Run: ri.ID, I: i,
					T:       ri.started.Add(time.Duration(i) * time.Second).Sub(inv.created).Seconds(),
					Goodput: b.Goodput[i][1], Offered: rows[i].OfferedRPS, P99MS: rows[i].P99MS, Frame: b.Frames[i]}); err != nil {
					return
				}
			}
			newRows += len(rows) - sent
			sentRows[ri.ID] = len(rows)
		}
		if inv.Done {
			if newRows == 0 {
				quietAfterDone++
			}
			if quietAfterDone >= 2 {
				_ = writeSSE(w, f, "done", map[string]any{"id": inv.ID, "state": inv.State})
				return
			}
		}
		if _, err := os.Stat(filepath.Join(dir)); err != nil || time.Now().After(deadline) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
