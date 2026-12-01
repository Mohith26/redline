package intake

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDraftScansMoreLanguages(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"hs/Main.hs":     "main = scotty 3000 $ do\n  get \"/users\" handler\nstate <- newMVar 0\nr <- timeout 5000000 act\nq <- newTBQueueIO 100\nrecovering policy hs act\n",
		"rs/src/main.rs": "#[get(\"/items\")]\nasync fn items() {}\nlet m = Mutex<u32>::new(0);\nlet t = Duration::from_millis(250);\nlet p = PgPoolOptions::new().max_connections(5);\nlet (tx, rx) = mpsc::unbounded_channel();\n",
		"java/App.java":  "@GetMapping(\"/orders\")\npublic synchronized void f() {}\nconfig.setMaximumPoolSize(10);\nconn.setReadTimeout(2000);\nnew LinkedBlockingQueue<>();\n",
		"kt/App.kt":      "@PostMapping(path = \"/pay\")\nval lock = ReentrantLock()\nmaxAttempts = 5\n",
		"rb/app.rb":      "get '/health' do\nend\nLOCK = Mutex.new\nhttp.read_timeout = 3\npool: 5\n",
	}
	for p, b := range files {
		os.MkdirAll(filepath.Join(dir, filepath.Dir(p)), 0o755)
		os.WriteFile(filepath.Join(dir, p), []byte(b), 0o644)
	}
	sm, err := Draft(dir)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]map[string]bool{}
	for _, s := range sm.Services {
		for _, k := range s.Knobs {
			f, _, _ := cutEvidence(k.Evidence)
			ext := filepath.Ext(f)
			if kinds[ext] == nil {
				kinds[ext] = map[string]bool{}
			}
			kinds[ext][k.Kind] = true
		}
	}
	want := map[string][]string{
		".hs":   {"lock", "timeout", "queue", "retry"},
		".rs":   {"lock", "timeout", "pool", "queue"},
		".java": {"lock", "timeout", "pool", "queue"},
		".kt":   {"lock", "retry"},
		".rb":   {"lock", "timeout", "pool"},
	}
	for ext, ks := range want {
		for _, k := range ks {
			if !kinds[ext][k] {
				t.Errorf("%s: no %s knob (got %v)", ext, k, kinds[ext])
			}
		}
	}
	routes := map[string]bool{}
	for _, r := range sm.Routes {
		routes[r.Method+" "+r.Path] = true
	}
	for _, r := range []string{"GET /users", "GET /items", "GET /orders", "POST /pay", "GET /health"} {
		if !routes[r] {
			t.Errorf("route %s missing (got %v)", r, routes)
		}
	}
}

func cutEvidence(ev string) (string, string, bool) {
	for i := len(ev) - 1; i >= 0; i-- {
		if ev[i] == ':' {
			return ev[:i], ev[i+1:], true
		}
	}
	return ev, "", false
}
