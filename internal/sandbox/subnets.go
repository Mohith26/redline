package sandbox

import (
	"context"
	"fmt"
	"hash/fnv"
	"net"
	"sort"
	"strings"
)

// Redline networks get explicit /24 subnets from SubnetBase (10.231.0.0 to
// 10.238.255.0, 2048 /24s), a range Docker's default address pools do not
// use. This keeps investigations from exhausting the default pools that
// other projects on the same daemon rely on.
const (
	subnetFirstOctet2 = 231
	subnetBlocks      = 8 * 256
)

// SubnetBase describes the range, for docs and messages.
const SubnetBase = "10.231.0.0/13 (10.231.0.0 - 10.238.255.255)"

// UsedSubnets lists every IPv4 subnet configured on the daemon's networks.
func UsedSubnets(ctx context.Context) ([]*net.IPNet, error) {
	ids, err := runDocker(ctx, 0, "network", "ls", "-q")
	if err != nil {
		return nil, err
	}
	f := strings.Fields(ids)
	if len(f) == 0 {
		return nil, nil
	}
	args := append([]string{"network", "inspect", "--format", "{{range .IPAM.Config}}{{.Subnet}} {{end}}"}, f...)
	out, err := runDocker(ctx, 0, args...)
	if err != nil {
		// A network removed between ls and inspect: retry once.
		ids, _ = runDocker(ctx, 0, "network", "ls", "-q")
		args = append([]string{"network", "inspect", "--format", "{{range .IPAM.Config}}{{.Subnet}} {{end}}"}, strings.Fields(ids)...)
		if out, err = runDocker(ctx, 0, args...); err != nil {
			return nil, err
		}
	}
	return ParseSubnets(out), nil
}

// ParseSubnets parses whitespace-separated CIDRs, keeping IPv4 ones.
func ParseSubnets(s string) []*net.IPNet {
	var out []*net.IPNet
	for _, c := range strings.Fields(s) {
		if _, n, err := net.ParseCIDR(c); err == nil && n.IP.To4() != nil {
			out = append(out, n)
		}
	}
	return out
}

func overlaps(a, b *net.IPNet) bool { return a.Contains(b.IP) || b.Contains(a.IP) }

func block(i int) *net.IPNet {
	o2 := subnetFirstOctet2 + i/256
	o3 := i % 256
	_, n, _ := net.ParseCIDR(fmt.Sprintf("10.%d.%d.0/24", o2, o3))
	return n
}

// AllocSubnets picks one free /24 per name in the Redline range, probing
// from a start derived from key (the investigation id) so concurrent
// investigations rarely collide; used holds the daemon's current subnets.
// The result maps each name to a CIDR; names are assigned in sorted order.
func AllocSubnets(key string, names []string, used []*net.IPNet) (map[string]string, error) {
	h := fnv.New32a()
	h.Write([]byte(key))
	start := int(h.Sum32() % subnetBlocks)
	sorted := append([]string{}, names...)
	sort.Strings(sorted)
	out := map[string]string{}
	taken := append([]*net.IPNet{}, used...)
	i := 0
	for _, name := range sorted {
		found := false
		for ; i < subnetBlocks; i++ {
			b := block((start + i) % subnetBlocks)
			free := true
			for _, u := range taken {
				if overlaps(b, u) {
					free = false
					break
				}
			}
			if free {
				out[name] = b.String()
				taken = append(taken, b)
				found = true
				i++
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("no free /24 left in %s", SubnetBase)
		}
	}
	return out, nil
}

// IPAMBlock renders the compose ipam stanza for a subnet at the given
// indent ("" when subnet is empty).
func IPAMBlock(indent, subnet string) string {
	if subnet == "" {
		return ""
	}
	return indent + "ipam:\n" + indent + "  config:\n" + indent + "    - subnet: " + subnet + "\n"
}

// IsSubnetError reports a compose/daemon error caused by subnet allocation.
func IsSubnetError(s string) bool {
	return strings.Contains(s, "Pool overlaps") || strings.Contains(s, "fully subnetted") || strings.Contains(s, "overlaps with other one")
}
