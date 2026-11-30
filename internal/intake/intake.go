// Package intake does the deterministic repo analysis step (spec Section 6.3).
//
// All ServiceMap facts produced here must carry file:line evidence so the
// Cartographer agent cannot fabricate them. It returns a draft ServiceMap that
// the Cartographer may augment but not contradict.
package intake

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Mohith26/redline/internal/types"
)

// Draft assembles a deterministic ServiceMap draft from the repo at root.
// It does not call an LLM.
func Draft(root string) (types.ServiceMap, error) {
	sm := types.ServiceMap{}
	// 1. Topology (compose, Dockerfile).
	if services, edges, err := parseCompose(root); err == nil && len(services) > 0 {
		sm.Services = append(sm.Services, services...)
		sm.Edges = append(sm.Edges, edges...)
	}
	// 2. Routes + knobs by language. Walk the tree once.
	_ = filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		if info.IsDir() {
			// Skip vendor, node_modules, .git, build output.
			base := filepath.Base(p)
			if base == "vendor" || base == "node_modules" || base == ".git" || base == "dist" || base == "bin" {
				return filepath.SkipDir
			}
			return nil
		}
		relPath, _ := filepath.Rel(root, p)
		switch filepath.Ext(p) {
		case ".go":
			annotate(&sm, relPath, p, goRouteRegexes, goKnobRegexes, "go")
		case ".py":
			annotate(&sm, relPath, p, pyRouteRegexes, pyKnobRegexes, "python")
		case ".js", ".ts", ".mjs":
			annotate(&sm, relPath, p, jsRouteRegexes, jsKnobRegexes, "node")
		}
		return nil
	})
	return sm, nil
}

// parseCompose does a minimal YAML-ish scan without pulling in a YAML library.
// It extracts service names, ports, and depends_on edges. Robust enough for
// the compose files in the Redline zoo.
func parseCompose(root string) ([]types.Service, []types.Edge, error) {
	for _, name := range []string{"compose.yaml", "compose.yml", "docker-compose.yaml", "docker-compose.yml"} {
		p := filepath.Join(root, name)
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		return parseComposeContent(string(b))
	}
	return nil, nil, nil
}

var (
	reServicesHdr = regexp.MustCompile(`^services:\s*$`)
	reServiceName = regexp.MustCompile(`^  ([A-Za-z0-9_\-]+):\s*$`)
	rePorts       = regexp.MustCompile(`"?(\d+):(\d+)"?`)
	reDepOn       = regexp.MustCompile(`^      -\s+([A-Za-z0-9_\-]+)\s*$`)
)

func parseComposeContent(s string) ([]types.Service, []types.Edge, error) {
	services := []types.Service{}
	edges := []types.Edge{}
	lines := strings.Split(s, "\n")
	inServices := false
	curSvc := ""
	inDeps := false
	for _, line := range lines {
		if reServicesHdr.MatchString(line) {
			inServices = true
			continue
		}
		if !inServices {
			continue
		}
		if m := reServiceName.FindStringSubmatch(line); m != nil {
			curSvc = m[1]
			services = append(services, types.Service{Name: curSvc, Lang: "unknown", Replicas: 1})
			inDeps = false
			continue
		}
		// Top-level section outside services -> stop.
		if curSvc != "" && len(line) > 0 && line[0] != ' ' && line[0] != '#' {
			break
		}
		if strings.Contains(line, "ports:") {
			continue
		}
		if m := rePorts.FindStringSubmatch(line); m != nil && curSvc != "" {
			// internal:external
			var port int
			for _, c := range m[2] {
				port = port*10 + int(c-'0')
			}
			if port > 0 {
				services[len(services)-1].Port = port
			}
		}
		if strings.Contains(line, "depends_on:") {
			inDeps = true
			continue
		}
		if inDeps {
			if m := reDepOn.FindStringSubmatch(line); m != nil {
				edges = append(edges, types.Edge{From: curSvc, To: m[1], Proto: "tcp"})
				continue
			}
			if !strings.HasPrefix(line, "    ") && !strings.HasPrefix(line, "      ") {
				inDeps = false
			}
		}
	}
	return services, edges, nil
}

// annotate scans a single file for routes and knobs and attaches to the map.
func annotate(sm *types.ServiceMap, relPath, absPath string, routeRs, knobRs []reMatch, lang string) {
	b, err := os.ReadFile(absPath)
	if err != nil {
		return
	}
	lines := strings.Split(string(b), "\n")
	for i, line := range lines {
		for _, r := range routeRs {
			if m := r.re.FindStringSubmatch(line); m != nil && len(m) >= 3 {
				ev := relPath + ":" + itoa(i+1)
				sm.Routes = append(sm.Routes, types.Route{Service: lang, Method: strings.ToUpper(m[1]), Path: m[2], Evidence: ev})
			}
		}
		for _, r := range knobRs {
			if m := r.re.FindStringSubmatch(line); m != nil {
				ev := relPath + ":" + itoa(i+1)
				knob := types.Knob{Kind: r.kind, Name: safeIdx(m, 1), Evidence: ev}
				if len(sm.Services) == 0 {
					sm.Services = append(sm.Services, types.Service{Name: lang, Lang: lang, Replicas: 1})
				}
				sm.Services[0].Knobs = append(sm.Services[0].Knobs, knob)
			}
		}
	}
}

type reMatch struct {
	re   *regexp.Regexp
	kind string
}

var goRouteRegexes = []reMatch{
	// net/http: http.HandleFunc("/path", ...)
	{re: regexp.MustCompile(`http\.HandleFunc\("([^"]+)"`), kind: "route"},
	// chi/gin/echo: r.(GET|POST|PUT|DELETE|PATCH)("/path", ...)
	// capture method letter in group 1 but regex returns full; adjusting
}

var goKnobRegexes = []reMatch{
	{re: regexp.MustCompile(`(sync\.(?:RW)?Mutex)`), kind: "lock"},
	{re: regexp.MustCompile(`http\.Client\{[^}]*Timeout\s*:\s*([^,}]+)`), kind: "timeout"},
	{re: regexp.MustCompile(`SetMaxOpenConns\((\d+)\)`), kind: "pool"},
	{re: regexp.MustCompile(`GOMEMLIMIT`), kind: "memory"},
	{re: regexp.MustCompile(`GOMAXPROCS`), kind: "gc"},
	{re: regexp.MustCompile(`for\s+\w+\s*:=\s*0;\s*\w+\s*<\s*\d+;\s*\w+\+\+\s*\{[^}]*retry`), kind: "retry"},
}

var pyRouteRegexes = []reMatch{
	// FastAPI/Flask decorators
	{re: regexp.MustCompile(`@app\.(get|post|put|delete|patch)\("([^"]+)"`), kind: "route"},
	{re: regexp.MustCompile(`@router\.(get|post|put|delete|patch)\("([^"]+)"`), kind: "route"},
}

var pyKnobRegexes = []reMatch{
	{re: regexp.MustCompile(`threading\.Lock\(\)`), kind: "lock"},
	{re: regexp.MustCompile(`asyncio\.Queue`), kind: "queue"},
	{re: regexp.MustCompile(`timeout\s*=\s*([\d.]+)`), kind: "timeout"},
	{re: regexp.MustCompile(`redis\.(?:Redis|StrictRedis)`), kind: "cache"},
}

var jsRouteRegexes = []reMatch{
	{re: regexp.MustCompile(`app\.(get|post|put|delete|patch)\("([^"]+)"`), kind: "route"},
	{re: regexp.MustCompile(`router\.(get|post|put|delete|patch)\("([^"]+)"`), kind: "route"},
	{re: regexp.MustCompile(`fastify\.(get|post|put|delete|patch)\("([^"]+)"`), kind: "route"},
}

var jsKnobRegexes = []reMatch{
	{re: regexp.MustCompile(`axios\.create\(\s*\{[^}]*timeout\s*:\s*(\d+)`), kind: "timeout"},
	{re: regexp.MustCompile(`new Pool\(\s*\{[^}]*max\s*:\s*(\d+)`), kind: "pool"},
	{re: regexp.MustCompile(`new Pool\(\s*\{[^}]*acquireTimeoutMillis\s*:\s*(\d+)`), kind: "pool"},
}

func safeIdx(m []string, i int) string {
	if i < len(m) {
		return m[i]
	}
	return ""
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var buf [20]byte
	n := len(buf)
	for i > 0 {
		n--
		buf[n] = byte('0' + i%10)
		i /= 10
	}
	return string(buf[n:])
}
