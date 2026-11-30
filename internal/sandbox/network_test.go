package sandbox

import (
	"slices"
	"strings"
	"testing"
)

func TestSandboxNetworkInternalByDefault(t *testing.T) {
	s := New("abc")
	if !slices.Contains(s.NetworkCreateArgs(), "--internal") {
		t.Fatalf("default sandbox network must be internal: %v", s.NetworkCreateArgs())
	}
	if s.IngressNetworkName != "rl-abc-ingress" {
		t.Fatalf("ingress network name %q", s.IngressNetworkName)
	}
	e := NewWithOptions("abc", Options{AllowEgress: true})
	if slices.Contains(e.NetworkCreateArgs(), "--internal") {
		t.Fatalf("egress opt-in must not be internal: %v", e.NetworkCreateArgs())
	}
}

func TestComposeOverrideInternalNetwork(t *testing.T) {
	y, err := ComposeOverride(ComposeSpec{InvestigationID: "inv1", Entry: "edge", Port: 8080, Services: []string{"edge", "api", "store"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"networks:\n  default:\n    internal: true\n",
		"  api:\n    labels:\n      redline.investigation: \"inv1\"\n      redline.managed: \"true\"\n    ports: !reset []\n",
		"  edge:\n", "  store:\n",
		"  rl-ingress:\n    image: redline-rl-lb:local\n",
		"networks: [default, rl-ingress]",
		"ports: [\"127.0.0.1::8080\"]",
		`\"upstreams\":[\"http://edge:8080\"]`,
	} {
		if !strings.Contains(y, want) {
			t.Errorf("override missing %q:\n%s", want, y)
		}
	}
	if strings.Count(y, "127.0.0.1::") != 1 {
		t.Errorf("exactly one published port expected:\n%s", y)
	}
	eg, _ := ComposeOverride(ComposeSpec{InvestigationID: "inv1", Entry: "edge", Port: 8080, AllowEgress: true})
	if strings.Contains(eg, "internal: true") {
		t.Errorf("egress opt-in must not set internal:\n%s", eg)
	}
	if _, err := ComposeOverride(ComposeSpec{Entry: "edge", Port: 8080}); err == nil {
		t.Error("missing investigation id must error")
	}
}
