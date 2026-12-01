package api

// export.go writes a static "demo pack" for one investigation: everything
// the investigation and finding pages read from the API, plus one replay
// bundle per measured run, as files the web app can load with no server.
// The pack is built by the same code that serves the API, from the run
// directory's measured rows and records; nothing is added by hand.

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Mohith26/redline/internal/replay"
)

// DemoPack is the static file the web app reads for a recorded
// investigation (pack.json.gz).
type DemoPack struct {
	Version       int             `json:"version"`
	Investigation *Investigation  `json:"investigation"`
	Cards         []caseCard      `json:"cards"`
	Finding       *findingView    `json:"finding,omitempty"`
	Topology      replay.Topology `json:"topology"`
	Phases        []phaseMsg      `json:"phase_events"`
	Runs          []string        `json:"bundles"`
	ExportedAt    string          `json:"exported_at"`
	Source        string          `json:"source"`
}

// DemoSample is one entry of web/public/bundles/index.json. Every number in
// Title and Detail is copied from Values, which come from the run record.
type DemoSample struct {
	Pack          string `json:"pack"`
	File          string `json:"file"`
	Investigation string `json:"investigation"`
	Run           string `json:"run"`
	Target        string `json:"target"`
	Status        string `json:"status"`
	Title         string `json:"title"`
	Detail        string `json:"detail"`
	FullChain     bool   `json:"full_chain"`
	// Fix is the recorded VERIFY outcome: "accepted", "rejected", or
	// "none" when no fix was verified (for example --detect-only).
	Fix    string             `json:"fix"`
	Values map[string]float64 `json:"values"`
}

// ExportPack writes <outDir>/<invID>/pack.json.gz and one
// <run>.replay.json.gz per run, and returns the sample entry for the key
// run.
func ExportPack(runsDir, invID, outDir string) (*DemoSample, error) {
	dir, err := findInvDir(runsDir, invID)
	if err != nil {
		return nil, fmt.Errorf("export: %s not found under %s", invID, runsDir)
	}
	inv, err := loadInvestigation(dir)
	if err != nil {
		return nil, err
	}
	packDir := filepath.Join(outDir, inv.ID)
	if err := os.MkdirAll(packDir, 0o755); err != nil {
		return nil, err
	}
	top, err := replay.TopologyFromRunDir(dir)
	if err != nil {
		return nil, err
	}
	top = liveTopology(inv, top)
	pack := &DemoPack{Version: 1, Investigation: inv, Cards: caseBoard(inv), Topology: top,
		ExportedAt: time.Now().UTC().Format(time.RFC3339), Source: "internal/api ExportPack from " + inv.ID}
	if fv, err := buildFindingView(inv); err == nil {
		pack.Finding = fv
	}
	_, events := readDB(dir)
	for _, e := range events {
		pack.Phases = append(pack.Phases, phaseMsg{Name: e.Step, Kind: e.Kind,
			At: e.At.UTC().Format(time.RFC3339Nano), T: e.At.Sub(inv.created).Seconds()})
	}
	for i := range inv.Runs {
		r := &inv.Runs[i]
		b, err := buildBundle(inv, r.ID)
		if err != nil || len(b.Frames) == 0 {
			continue
		}
		if err := writeGz(filepath.Join(packDir, r.ID+".replay.json.gz"), b, true); err != nil {
			return nil, err
		}
		pack.Runs = append(pack.Runs, r.ID)
	}
	if err := writeGz(filepath.Join(packDir, "pack.json.gz"), pack, false); err != nil {
		return nil, err
	}
	return sampleFor(inv, pack), nil
}

func writeGz(path string, v any, isBundle bool) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if isBundle {
		if b, ok := v.(*replay.Bundle); ok {
			return replay.Write(f, b)
		}
	}
	gz := gzip.NewWriter(f)
	if err := json.NewEncoder(gz).Encode(v); err != nil {
		return err
	}
	return gz.Close()
}

func r2(x float64) float64 { return math.Round(x*100) / 100 }

// sampleFor writes the index entry from the key run's record.
func sampleFor(inv *Investigation, pack *DemoPack) *DemoSample {
	s := &DemoSample{Pack: inv.ID, Investigation: inv.ID, Target: inv.Target, Status: inv.Status, Values: map[string]float64{}}
	kr := inv.run(inv.KeyRun)
	if kr == nil {
		s.Title = inv.Target
		return s
	}
	s.Run = kr.ID
	s.File = inv.ID + "/" + kr.ID + ".replay.json.gz"
	s.Values["rows"] = float64(kr.Stats.Rows)
	s.Values["goodput_min_pct"] = math.Round(kr.Stats.GoodputMin * 100)
	s.Values["goodput_tail_pct"] = math.Round(kr.Stats.GoodputTail * 100)
	s.Values["trials"] = float64(len(inv.Runs))
	verdict := ""
	if kr.Trial != nil {
		verdict = strings.ToLower(strings.ReplaceAll(kr.Trial.Verdict, "_", " "))
		s.Values["trial_n"] = float64(kr.Trial.N)
		if kr.LoadX > 0 {
			s.Values["load_x"] = r2(kr.LoadX)
		}
	}
	status := strings.ToLower(strings.ReplaceAll(inv.Status, "_", " "))
	if status == "" {
		status = "recorded"
	}
	s.Title = fmt.Sprintf("%s, %s", inv.Target, status)
	if kr.Trial != nil {
		s.Title = fmt.Sprintf("%s, %s: trial %d %s at %.2fx measured load", inv.Target, status, kr.Trial.N, verdict, r2(kr.LoadX))
	}
	s.Detail = fmt.Sprintf("%d trials; this one %d s recorded, goodput low %.0f%%, at the end %.0f%%",
		len(inv.Runs), kr.Stats.Rows, s.Values["goodput_min_pct"], s.Values["goodput_tail_pct"])
	s.Fix = "none"
	if pack.Finding != nil && pack.Finding.Fix != nil && pack.Finding.Fix.Patch != "" {
		var v struct {
			Accepted bool  `json:"accepted"`
			Repeats  int   `json:"repeats"`
			Trials   []int `json:"trials"`
		}
		if len(pack.Finding.Verify) > 0 && json.Unmarshal(pack.Finding.Verify, &v) == nil && v.Repeats > 0 && len(v.Trials) > 0 {
			s.FullChain = true
			s.Fix = "rejected"
			if v.Accepted {
				s.Fix = "accepted"
			}
			s.Detail += "; fix " + s.Fix + " by VERIFY"
		}
	}
	return s
}

// DemoIndex is web/public/bundles/index.json.
type DemoIndex struct {
	Note           string       `json:"note"`
	NumcheckInputs string       `json:"numcheck_inputs,omitempty"`
	Samples        []DemoSample `json:"samples"`
}

// WriteIndex writes index.json for the given samples (sorted: an accepted
// fix first, then other full chains, then by target).
func WriteIndex(outDir string, samples []DemoSample) error {
	rank := func(d DemoSample) int {
		switch {
		case d.Fix == "accepted":
			return 0
		case d.FullChain:
			return 1
		}
		return 2
	}
	sort.SliceStable(samples, func(i, j int) bool {
		if ri, rj := rank(samples[i]), rank(samples[j]); ri != rj {
			return ri < rj
		}
		return samples[i].Target < samples[j].Target
	})
	idx := DemoIndex{
		Note:    "Written by `go run ./internal/api/exportdemo`; each sample is a recorded investigation exported from its run directory. Numbers in titles are copied from values, which come from the run's measured trial records; results/web_demo_bundles.json carries the same values.",
		Samples: samples,
	}
	b, err := json.MarshalIndent(idx, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(outDir, "index.json"), append(b, '\n'), 0o644)
}
