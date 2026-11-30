package probe

import (
	"strconv"
	"strings"
)

// parsePercent strips a trailing '%' and parses the number. Returns 0 on error.
func parsePercent(s string) float64 {
	s = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(s), "%"))
	if s == "" {
		return 0
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0
	}
	return v
}

// parseSize parses "123MiB" / "4.56GiB" / "789B" from docker stats output.
// Supports binary units (KiB, MiB, GiB, TiB) and decimal (kB, MB, GB, TB, B).
func parseSize(s string) uint64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	// Find split between number and unit.
	i := 0
	for i < len(s) {
		c := s[i]
		if (c >= '0' && c <= '9') || c == '.' || c == '-' || c == '+' {
			i++
			continue
		}
		break
	}
	numStr := s[:i]
	unit := strings.TrimSpace(s[i:])
	n, err := strconv.ParseFloat(numStr, 64)
	if err != nil {
		return 0
	}
	switch strings.ToLower(unit) {
	case "b":
		return uint64(n)
	case "kb":
		return uint64(n * 1e3)
	case "mb":
		return uint64(n * 1e6)
	case "gb":
		return uint64(n * 1e9)
	case "tb":
		return uint64(n * 1e12)
	case "kib":
		return uint64(n * 1024)
	case "mib":
		return uint64(n * 1024 * 1024)
	case "gib":
		return uint64(n * 1024 * 1024 * 1024)
	case "tib":
		return uint64(n * 1024 * 1024 * 1024 * 1024)
	default:
		return 0
	}
}

// parseMemUsage takes "123MiB / 2GiB" and returns (used, limit).
func parseMemUsage(s string) (used, limit uint64) {
	parts := strings.SplitN(s, "/", 2)
	if len(parts) != 2 {
		return parseSize(s), 0
	}
	return parseSize(parts[0]), parseSize(parts[1])
}

// parseNetIO takes "1.23kB / 4.56kB" and returns (in, out).
func parseNetIO(s string) (in, out uint64) {
	parts := strings.SplitN(s, "/", 2)
	if len(parts) != 2 {
		return 0, 0
	}
	return parseSize(parts[0]), parseSize(parts[1])
}
