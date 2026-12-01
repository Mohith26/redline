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
	// Private files (answer key, calibration notes, anything the bench lists
	// in .redline-private) never feed the extractor.
	priv := LoadPrivate(root)
	_ = filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		if rel, rerr := filepath.Rel(root, p); rerr == nil && rel != "." && priv.IsPrivate(rel) {
			if info.IsDir() {
				return filepath.SkipDir
			}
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
		case ".hs":
			annotate(&sm, relPath, p, hsRouteRegexes, hsKnobRegexes, "haskell")
		case ".rs":
			annotate(&sm, relPath, p, rsRouteRegexes, rsKnobRegexes, "rust")
		case ".java", ".kt":
			annotate(&sm, relPath, p, jvmRouteRegexes, jvmKnobRegexes, "jvm")
		case ".rb":
			annotate(&sm, relPath, p, rbRouteRegexes, rbKnobRegexes, "ruby")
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
// Knobs are attached to the service whose compose-declared name matches the
// first directory component of relPath (e.g. src/gateway/main.go -> gateway).
// If no such service exists, a synthetic one is created.
func annotate(sm *types.ServiceMap, relPath, absPath string, routeRs, knobRs []reMatch, lang string) {
	b, err := os.ReadFile(absPath)
	if err != nil {
		return
	}
	svcName := serviceNameFromPath(relPath, lang)
	svcIdx := findOrCreateService(sm, svcName, lang)
	lines := strings.Split(string(b), "\n")
	for i, line := range lines {
		for _, r := range routeRs {
			if m := r.re.FindStringSubmatch(line); m != nil && len(m) >= 3 {
				ev := relPath + ":" + itoa(i+1)
				sm.Routes = append(sm.Routes, types.Route{Service: svcName, Method: strings.ToUpper(m[1]), Path: m[2], Evidence: ev})
			}
		}
		for _, r := range knobRs {
			if m := r.re.FindStringSubmatch(line); m != nil {
				ev := relPath + ":" + itoa(i+1)
				knob := types.Knob{Kind: r.kind, Name: safeIdx(m, 1), Evidence: ev}
				sm.Services[svcIdx].Knobs = append(sm.Services[svcIdx].Knobs, knob)
			}
		}
	}
}

// serviceNameFromPath derives a service name from the first-after-src/ component
// of a relative path. Paths like "src/foo/main.go" return "foo". Paths without
// a src/ prefix fall back to the language name.
func serviceNameFromPath(relPath, lang string) string {
	parts := strings.Split(filepath.ToSlash(relPath), "/")
	if len(parts) >= 3 && parts[0] == "src" {
		return parts[1]
	}
	if len(parts) >= 2 && parts[0] == "src" {
		return lang
	}
	if len(parts) >= 2 {
		return parts[0]
	}
	return lang
}

func findOrCreateService(sm *types.ServiceMap, name, lang string) int {
	for i := range sm.Services {
		if sm.Services[i].Name == name {
			if sm.Services[i].Lang == "" || sm.Services[i].Lang == "unknown" {
				sm.Services[i].Lang = lang
			}
			return i
		}
	}
	sm.Services = append(sm.Services, types.Service{Name: name, Lang: lang, Replicas: 1})
	return len(sm.Services) - 1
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
	{re: regexp.MustCompile(`Timeout\s*:\s*(\d+)\s*\*\s*time\.(Millisecond|Second)`), kind: "timeout"},
	{re: regexp.MustCompile(`Timeout\s*:\s*time\.Duration\((\d+)\)`), kind: "timeout"},
	{re: regexp.MustCompile(`SetMaxOpenConns\((\d+)\)`), kind: "pool"},
	{re: regexp.MustCompile(`GOMEMLIMIT`), kind: "memory"},
	{re: regexp.MustCompile(`GOMAXPROCS`), kind: "gc"},
	// Bare retry loops: `for i := 0; i < N; i++` is the Go idiom for a retry
	// loop. We flag any such loop with N in {2..10}; false positives are fine,
	// the planner dedupes and the judge is deterministic.
	{re: regexp.MustCompile(`for\s+\w+\s*:=\s*0;\s*\w+\s*<\s*([2-9]|10);\s*\w+\+\+`), kind: "retry"},
	// Unbounded queue: `xs.items = append(xs.items, ...)` is a common Go
	// pattern for a slice-backed in-process queue. We flag the assignment half;
	// Go's RE2 doesn't support backreferences so we match `.items = append(`
	// without requiring the receiver names to match.
	{re: regexp.MustCompile(`\.items\s*=\s*append\(`), kind: "queue"},
	// Unbuffered channels used as queues: `make(chan T)` with no capacity.
	{re: regexp.MustCompile(`make\(chan\s+\w+\)`), kind: "queue"},
	// Fan-out: a for-loop with a numeric bound used as a shard-count that
	// issues HTTP calls or goroutines inside. We flag any `for i := 0; i < N;`
	// where N >= 10 (shard counts are usually that high).
	{re: regexp.MustCompile(`for\s+\w+\s*:=\s*0;\s*\w+\s*<\s*([1-9]\d{1,2});\s*\w+\+\+`), kind: "fan_out"},
	// Least-conn / LB intention (zoo targets use the string directly).
	{re: regexp.MustCompile(`"least_conn"|"round_robin"`), kind: "lb_policy"},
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
	{re: regexp.MustCompile(`cache\.(?:get|set|clear|flushall|flushdb)`), kind: "cache"},
	{re: regexp.MustCompile(`for\s+\w+\s+in\s+range\(\s*([2-9]|10)\s*\)`), kind: "retry"},
	// Health check endpoints (a health check is a reliability knob: what it
	// reports decides whether an LB keeps sending traffic).
	{re: regexp.MustCompile(`@app\.(?:get|route)\("/health[^"]*"`), kind: "health"},
	// Words that mark backlog / replay / restart handling.
	{re: regexp.MustCompile(`\b(backlog|replay|buffer|restart)\b`), kind: "recovery"},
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
	// Bare `max: N` in a Pool / connection options object.
	{re: regexp.MustCompile(`\bmax\s*:\s*(\d{1,2})\b`), kind: "pool"},
	// Short request/upstream timeouts in Node code.
	{re: regexp.MustCompile(`requestTimeout\s*:\s*(\d+)`), kind: "timeout"},
	{re: regexp.MustCompile(`\btimeout\s*:\s*(\d{2,5})\b`), kind: "timeout"},
	// Retry loops in JS: `for (let i = 0; i < N; i++)`.
	{re: regexp.MustCompile(`for\s*\(\s*(?:let|var|const)?\s*\w+\s*=\s*0\s*;\s*\w+\s*<\s*([2-9]|10)\s*;`), kind: "retry"},
}

// Haskell (scotty/servant/warp idioms).
var hsRouteRegexes = []reMatch{
	{re: regexp.MustCompile(`^\s*(get|post|put|delete|patch)\s+"(/[^"]*)"`), kind: "route"},
}

var hsKnobRegexes = []reMatch{
	{re: regexp.MustCompile(`\b(newMVar|newEmptyMVar|modifyMVar_?|takeMVar|newTVarIO|atomically)\b`), kind: "lock"},
	{re: regexp.MustCompile(`\btimeout\s+\(?(\d+)`), kind: "timeout"},
	{re: regexp.MustCompile(`responseTimeout(?:Micro)?\s*\(?(\d+)`), kind: "timeout"},
	{re: regexp.MustCompile(`\b(createPool|newPool|withResource)\b`), kind: "pool"},
	{re: regexp.MustCompile(`\b(newTBQueue(?:IO)?|newTQueue(?:IO)?|newChan|newTChan(?:IO)?)\b`), kind: "queue"},
	{re: regexp.MustCompile(`\b(retrying|recovering|recoverAll|limitRetries)\b`), kind: "retry"},
	{re: regexp.MustCompile(`\b(setTimeout|setOnException)\b`), kind: "health"},
}

// Rust (actix attribute routes, tokio/std sync, sqlx/deadpool pools).
var rsRouteRegexes = []reMatch{
	{re: regexp.MustCompile(`#\[(get|post|put|delete|patch)\("([^"]+)"`), kind: "route"},
}

var rsKnobRegexes = []reMatch{
	{re: regexp.MustCompile(`\b((?:tokio::sync::)?(?:Mutex|RwLock))<`), kind: "lock"},
	{re: regexp.MustCompile(`Duration::from_(?:millis|secs)\((\d+)\)`), kind: "timeout"},
	{re: regexp.MustCompile(`\.(?:max_size|max_connections)\((\d+)\)`), kind: "pool"},
	{re: regexp.MustCompile(`mpsc::(unbounded_channel)|mpsc::channel(?:::<[^>]*>)?\((\d+)\)`), kind: "queue"},
	{re: regexp.MustCompile(`for\s+\w+\s+in\s+0\.\.=?([2-9]|10)\b`), kind: "retry"},
}

// Java and Kotlin (Spring, Hikari, java.util.concurrent).
var jvmRouteRegexes = []reMatch{
	{re: regexp.MustCompile(`@(Get|Post|Put|Delete|Patch)Mapping\(\s*(?:value\s*=\s*|path\s*=\s*)?"([^"]+)"`), kind: "route"},
}

var jvmKnobRegexes = []reMatch{
	{re: regexp.MustCompile(`\b(synchronized|ReentrantLock|ReentrantReadWriteLock)\b`), kind: "lock"},
	{re: regexp.MustCompile(`set(?:Connect|Read|Connection)Timeout\((\d+)`), kind: "timeout"},
	{re: regexp.MustCompile(`Duration\.of(?:Millis|Seconds)\((\d+)\)`), kind: "timeout"},
	{re: regexp.MustCompile(`(?:setMaximumPoolSize\(|maximumPoolSize\s*=\s*|maxPoolSize\s*=\s*)(\d+)`), kind: "pool"},
	{re: regexp.MustCompile(`\b(LinkedBlockingQueue|ConcurrentLinkedQueue)\b|ArrayBlockingQueue<?[^(]*\((\d+)`), kind: "queue"},
	{re: regexp.MustCompile(`maxAttempts\s*[=:(]\s*(\d+)`), kind: "retry"},
}

// Ruby (Sinatra/Rails routes, Mutex, Net::HTTP timeouts, pool sizes).
var rbRouteRegexes = []reMatch{
	{re: regexp.MustCompile(`^\s*(get|post|put|delete|patch)\s+['"](/[^'"]*)['"]`), kind: "route"},
}

var rbKnobRegexes = []reMatch{
	{re: regexp.MustCompile(`\b(Mutex\.new|Monitor\.new)`), kind: "lock"},
	{re: regexp.MustCompile(`(?:open_timeout|read_timeout|timeout)\s*[:=]\s*(\d+)`), kind: "timeout"},
	{re: regexp.MustCompile(`\bpool(?:_size)?\s*[:=]\s*(\d+)`), kind: "pool"},
	{re: regexp.MustCompile(`\b(?:attempts|tries|retries)\s*[:=]\s*(\d+)`), kind: "retry"},
	{re: regexp.MustCompile(`\b(Queue\.new|SizedQueue\.new\((\d+)\))`), kind: "queue"},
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
