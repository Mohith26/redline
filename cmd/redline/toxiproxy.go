// toxiproxy.go puts toxiproxy in front of every dependency edge (Section
// 7.2) so the network levers L5-L7 can target any edge.
//
// Layout (a second compose override, runs/<inv>/compose.toxiproxy.yaml):
//   - each dependency D moves to its own internal network rl-dep-D and
//     leaves the project default network;
//   - one toxiproxy container (service rl-toxiproxy) joins the default
//     network with network aliases for every dependency, and each rl-dep-D
//     network with aliases for every dependency except D; it forwards
//     D:<port> to D's own container;
//   - so every caller that dials D:<port>, the entry replicas and the other
//     dependencies alike, goes through toxiproxy, with no change to the
//     target's code or config. The proxy for D is named D (the name the
//     lever plan uses).
//   - the admin API (8474) is published on 127.0.0.1 only, through the
//     rl-ingress bridge the load balancer already uses.
//
// A dependency whose listening port cannot be found (compose ports/expose,
// or a "D:<port>" reference anywhere in the compose file) is left direct and
// reported; nothing is guessed.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Mohith26/redline/internal/sandbox"
)

const (
	toxiproxyService = "rl-toxiproxy"
	toxiproxyImage   = "ghcr.io/shopify/toxiproxy:latest"
	toxiproxyAdmin   = 8474
)

// depEdge is one proxied dependency.
type depEdge struct {
	Name string `json:"name"`
	Port int    `json:"port"`
}

func (rc *runCtx) toxiOverridePath() string {
	return filepath.Join(rc.runsDir, "compose.toxiproxy.yaml")
}

// dependencyPorts finds the listening port of each dependency from the
// compose file: its ports/expose entries, else a "<dep>:<port>" reference in
// any other service's config (for example MAILBOX_URL: http://mailbox:8081).
func dependencyPorts(compose string, deps []string) (found []depEdge, missing []string) {
	blocks := composeServiceBlocks(compose)
	for _, d := range deps {
		port := 0
		if b, ok := blocks[d]; ok {
			if m := portOrExposeRE.FindStringSubmatch(b); m != nil {
				for _, g := range m[1:] {
					if g != "" {
						port, _ = strconv.Atoi(g)
						break
					}
				}
			}
		}
		if port == 0 {
			re := regexp.MustCompile(`(?:^|[^A-Za-z0-9_.-])` + regexp.QuoteMeta(d) + `:(\d{2,5})\b`)
			for name, b := range blocks {
				if name == d {
					continue
				}
				if m := re.FindStringSubmatch(b); m != nil {
					port, _ = strconv.Atoi(m[1])
					break
				}
			}
		}
		if port > 0 {
			found = append(found, depEdge{Name: d, Port: port})
		} else {
			missing = append(missing, d)
		}
	}
	return found, missing
}

// portOrExposeRE takes the container port of the first ports entry
// ("H:C" or "C") or the first expose entry.
var portOrExposeRE = regexp.MustCompile(`(?s)(?:ports:\s*\[?\s*-?\s*"?(?:[0-9.]+:)?(?:\d+:)?(\d+)|expose:\s*\[?\s*-?\s*"?(\d+))`)

// composeServiceBlocks returns each top-level service's text block.
func composeServiceBlocks(s string) map[string]string {
	out := map[string]string{}
	in := false
	cur := ""
	var sb strings.Builder
	flush := func() {
		if cur != "" {
			out[cur] = sb.String()
		}
		sb.Reset()
	}
	for _, line := range strings.Split(s, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "#") {
			flush()
			cur = ""
			in = strings.HasPrefix(line, "services:")
			continue
		}
		if !in {
			continue
		}
		if strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "   ") && strings.HasSuffix(strings.TrimSpace(line), ":") {
			flush()
			cur = strings.TrimSuffix(strings.TrimSpace(line), ":")
			continue
		}
		sb.WriteString(line + "\n")
	}
	flush()
	return out
}

// writeToxiproxyOverride writes the toxiproxy override and its config, or
// removes a stale one and returns "" when no dependency can be proxied.
func (rc *runCtx) writeToxiproxyOverride() (string, []string, error) {
	path := rc.toxiOverridePath()
	os.Remove(path)
	b, err := os.ReadFile(rc.composeFile)
	if err != nil {
		return "", nil, err
	}
	edges, missing := dependencyPorts(string(b), rc.target.Dependencies)
	// One listener per port in the single toxiproxy container.
	seenPort := map[int]string{}
	var use []depEdge
	for _, e := range edges {
		if other, dup := seenPort[e.Port]; dup {
			missing = append(missing, fmt.Sprintf("%s (port %d already proxied for %s)", e.Name, e.Port, other))
			continue
		}
		seenPort[e.Port] = e.Name
		use = append(use, e)
	}
	if len(use) == 0 {
		return "", missing, nil
	}
	sort.Slice(use, func(i, j int) bool { return use[i].Name < use[j].Name })
	type proxyCfg struct {
		Name     string `json:"name"`
		Listen   string `json:"listen"`
		Upstream string `json:"upstream"`
		Enabled  bool   `json:"enabled"`
	}
	var cfg []proxyCfg
	for _, e := range use {
		cfg = append(cfg, proxyCfg{Name: e.Name, Listen: fmt.Sprintf("0.0.0.0:%d", e.Port),
			Upstream: fmt.Sprintf("%s-%s-1:%d", rc.projectName, e.Name, e.Port), Enabled: true})
	}
	cfgPath, _ := filepath.Abs(filepath.Join(rc.runsDir, "toxiproxy.json"))
	cb, _ := json.MarshalIndent(cfg, "", "  ")
	if err := os.WriteFile(cfgPath, cb, 0o644); err != nil {
		return "", nil, err
	}
	lab := func(sb *strings.Builder, indent string) {
		sb.WriteString(indent + "labels:\n")
		sb.WriteString(indent + "  redline.managed: \"true\"\n")
		sb.WriteString(indent + "  redline.investigation: \"" + rc.invID + "\"\n")
	}
	names := func(skip string) string {
		var n []string
		for _, e := range use {
			if e.Name != skip {
				n = append(n, e.Name)
			}
		}
		return strings.Join(n, ", ")
	}
	var sb strings.Builder
	sb.WriteString("networks:\n")
	for _, e := range use {
		sb.WriteString("  rl-dep-" + e.Name + ":\n")
		if !rc.target.AllowEgress {
			sb.WriteString("    internal: true\n")
		}
		lab(&sb, "    ")
		sb.WriteString(sandbox.IPAMBlock("    ", rc.subnets["rl-dep-"+e.Name]))
	}
	sb.WriteString("services:\n")
	for _, e := range use {
		sb.WriteString("  " + e.Name + ":\n")
		sb.WriteString("    networks: !override [rl-dep-" + e.Name + "]\n")
	}
	sb.WriteString("  " + toxiproxyService + ":\n")
	sb.WriteString("    image: " + toxiproxyImage + "\n")
	lab(&sb, "    ")
	sb.WriteString("    command: [\"-host=0.0.0.0\", \"-config=/etc/toxiproxy.json\"]\n")
	sb.WriteString("    volumes:\n      - \"" + cfgPath + ":/etc/toxiproxy.json:ro\"\n")
	sb.WriteString(fmt.Sprintf("    ports: [\"127.0.0.1::%d\"]\n", toxiproxyAdmin))
	sb.WriteString("    mem_limit: 256m\n")
	sb.WriteString("    networks:\n")
	sb.WriteString("      default:\n        aliases: [" + names("") + "]\n")
	// Internal networks cannot publish ports: the admin API is published
	// through the ingress bridge (Redline infrastructure, not the target).
	sb.WriteString("      " + sandbox.ComposeIngressService + ": {}\n")
	for _, e := range use {
		if a := names(e.Name); a != "" {
			sb.WriteString("      rl-dep-" + e.Name + ":\n        aliases: [" + a + "]\n")
		} else {
			sb.WriteString("      rl-dep-" + e.Name + ": {}\n")
		}
	}
	if err := os.WriteFile(path, []byte(sb.String()), 0o644); err != nil {
		return "", nil, err
	}
	return path, missing, nil
}

// toxiproxyURL returns the toxiproxy admin URL on 127.0.0.1, or "" when the
// fleet has no toxiproxy.
func (rc *runCtx) toxiproxyURL(ctx context.Context) string {
	if !fileExists(rc.toxiOverridePath()) {
		return ""
	}
	out, err := runCmdOut(ctx, "docker", rc.composeArgs("port", toxiproxyService, strconv.Itoa(toxiproxyAdmin)), 15*time.Second)
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(strings.Split(strings.TrimSpace(out), "\n")[0])
	if line == "" {
		return ""
	}
	return "http://" + strings.Replace(line, "0.0.0.0", "127.0.0.1", 1)
}
