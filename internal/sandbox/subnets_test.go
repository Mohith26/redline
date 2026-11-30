package sandbox

import (
	"net"
	"strings"
	"testing"
)

func TestAllocSubnetsAvoidsUsedAndDefaultPools(t *testing.T) {
	used := ParseSubnets("172.17.0.0/16 192.168.0.0/20 10.231.0.0/24 10.231.1.0/24 fd00::/64 bogus")
	if len(used) != 4 {
		t.Fatalf("parsed %d IPv4 subnets", len(used))
	}
	names := []string{"default", "rl-ingress", "rl-dep-a", "rl-dep-b"}
	m, err := AllocSubnets("inv_x", names, used)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, n := range names {
		c := m[n]
		_, ipn, err := net.ParseCIDR(c)
		if err != nil || !strings.HasPrefix(c, "10.23") {
			t.Fatalf("%s -> %q", n, c)
		}
		if ones, _ := ipn.Mask.Size(); ones != 24 {
			t.Fatalf("%s not a /24", c)
		}
		for _, u := range used {
			if overlaps(ipn, u) {
				t.Fatalf("%s overlaps used %s", c, u)
			}
		}
		if seen[c] {
			t.Fatalf("duplicate %s", c)
		}
		seen[c] = true
	}
	// Deterministic per key; different keys usually start elsewhere.
	m2, _ := AllocSubnets("inv_x", names, used)
	if m2["default"] != m["default"] {
		t.Fatal("not deterministic")
	}
	m3, _ := AllocSubnets("inv_y", names, used)
	if m3["default"] == m["default"] {
		t.Log("note: two keys started at the same block (possible, not an error)")
	}
	// A /16 covering the start forces probing past it.
	var all []*net.IPNet
	for i := 0; i < subnetBlocks; i++ {
		all = append(all, block(i))
	}
	if _, err := AllocSubnets("k", []string{"a"}, all); err == nil {
		t.Fatal("full range must fail")
	}
	if !IsSubnetError("Error response from daemon: Pool overlaps with other one on this address space") || IsSubnetError("no such image") {
		t.Fatal("IsSubnetError")
	}
	if !strings.Contains(IPAMBlock("  ", "10.231.5.0/24"), "subnet: 10.231.5.0/24") || IPAMBlock("  ", "") != "" {
		t.Fatal("IPAMBlock")
	}
}

func TestComposeOverrideWritesSubnets(t *testing.T) {
	ov, err := ComposeOverride(ComposeSpec{InvestigationID: "i", Entry: "api", Port: 8080,
		Subnets: map[string]string{"default": "10.231.9.0/24", ComposeIngressService: "10.231.10.0/24"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ov, "subnet: 10.231.9.0/24") || !strings.Contains(ov, "subnet: 10.231.10.0/24") {
		t.Fatalf("override:\n%s", ov)
	}
}
