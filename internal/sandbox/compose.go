package sandbox

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// ComposeIngressService is the service name of the rl-lb ingress that
// ComposeOverride adds. Callers discover the entry host port with
// `docker compose port <ComposeIngressService> <port>`.
const ComposeIngressService = "rl-ingress"

// DefaultIngressImage is the rl-lb image tag the override uses.
const DefaultIngressImage = "redline-rl-lb:local"

// ComposeSpec describes a compose-based target for ComposeOverride.
type ComposeSpec struct {
	InvestigationID string
	// Entry is the entry service name and Port its container port.
	Entry string
	Port  int
	// Services lists every service in the base compose file (entry
	// included). Each is labeled and has its published ports reset.
	Services []string
	// AllowEgress keeps the project network a normal bridge (target.yaml
	// opt-in). Default false: the network is internal, no route out.
	AllowEgress bool
	// IngressImage is the rl-lb image (default DefaultIngressImage).
	IngressImage string
	// IngressBuildContext, when set, is the repo root; compose then builds
	// the ingress image from cmd/rl-lb/Dockerfile if it is missing.
	IngressBuildContext string
	// Subnets maps "default" and ComposeIngressService to explicit /24s
	// (AllocSubnets); empty means Docker's default pools.
	Subnets map[string]string
}

// ComposeOverride returns a docker compose override file implementing
// Section 7.1 for compose-based targets:
//
//   - the project's default network is redefined as internal (no outbound
//     internet) unless AllowEgress, and labeled for the reaper;
//   - every listed service is labeled and has its host ports reset, so no
//     target container publishes anything;
//   - a Redline rl-lb service (ComposeIngressService) joins both the
//     internal network and a separate ingress bridge, forwards to
//     Entry:Port, and is the only published port, bound to 127.0.0.1 on a
//     random host port.
//
// Requires docker compose 2.24+ for the !reset tag.
func ComposeOverride(spec ComposeSpec) (string, error) {
	if spec.InvestigationID == "" || spec.Entry == "" || spec.Port <= 0 {
		return "", fmt.Errorf("compose override needs investigation id, entry, and port")
	}
	img := spec.IngressImage
	if img == "" {
		img = DefaultIngressImage
	}
	labels := func(indent string) string {
		return indent + "labels:\n" +
			indent + "  " + LabelInvestigation + ": " + strconv.Quote(spec.InvestigationID) + "\n" +
			indent + "  " + LabelManaged + ": \"true\"\n"
	}
	port := strconv.Itoa(spec.Port)
	lbCfg, _ := json.Marshal(map[string]any{
		"listen_addr":      ":" + port,
		"stats_addr":       ":9090",
		"upstreams":        []string{"http://" + spec.Entry + ":" + port},
		"policy":           "round_robin",
		"upstream_timeout": "60s",
	})
	var b strings.Builder
	b.WriteString("networks:\n  default:\n")
	if !spec.AllowEgress {
		b.WriteString("    internal: true\n")
	}
	b.WriteString(labels("    "))
	b.WriteString(IPAMBlock("    ", spec.Subnets["default"]))
	b.WriteString("  " + ComposeIngressService + ":\n")
	b.WriteString(labels("    "))
	b.WriteString(IPAMBlock("    ", spec.Subnets[ComposeIngressService]))
	b.WriteString("services:\n")
	seen := map[string]bool{}
	svcs := append([]string{spec.Entry}, spec.Services...)
	for _, s := range svcs {
		if s == "" || seen[s] || s == ComposeIngressService {
			continue
		}
		seen[s] = true
		b.WriteString("  " + s + ":\n")
		b.WriteString(labels("    "))
		b.WriteString("    ports: !reset []\n")
	}
	b.WriteString("  " + ComposeIngressService + ":\n")
	b.WriteString("    image: " + img + "\n")
	if spec.IngressBuildContext != "" {
		b.WriteString("    build:\n      context: " + strconv.Quote(spec.IngressBuildContext) + "\n      dockerfile: cmd/rl-lb/Dockerfile\n")
	}
	b.WriteString(labels("    "))
	b.WriteString("    mem_limit: 512m\n")
	b.WriteString("    networks: [default, " + ComposeIngressService + "]\n")
	b.WriteString("    ports: [\"127.0.0.1::" + port + "\"]\n")
	b.WriteString("    depends_on: [" + spec.Entry + "]\n")
	b.WriteString("    environment:\n      RL_LB_JSON: " + strconv.Quote(string(lbCfg)) + "\n")
	b.WriteString("    entrypoint: [\"/bin/sh\", \"-c\", \"printf '%s' \\\"$$RL_LB_JSON\\\" > /tmp/lb.json && exec /usr/local/bin/rl-lb -config /tmp/lb.json\"]\n")
	return b.String(), nil
}
