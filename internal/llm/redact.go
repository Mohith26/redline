package llm

import (
	"regexp"
	"strings"
)

// Redact replaces obvious secret shapes with [REDACTED]. Applied to anything
// that might land in a cassette or log.
var keyPatterns = []*regexp.Regexp{
	regexp.MustCompile(`sk-[A-Za-z0-9_\-]{20,}`),                     // OpenAI
	regexp.MustCompile(`sk-ant-[A-Za-z0-9_\-]{20,}`),                 // Anthropic
	regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]{30,}`),                 // GitHub
	regexp.MustCompile(`AIza[0-9A-Za-z_\-]{20,}`),                    // Google
	regexp.MustCompile(`AKIA[0-9A-Z]{16}`),                           // AWS access key
	regexp.MustCompile(`(?i)(password|passwd|secret|token)\s*[:=]\s*[^\s"'&]+`),
}

// Redact returns a copy with secret-like substrings replaced.
func Redact(s string) string {
	for _, re := range keyPatterns {
		s = re.ReplaceAllString(s, "[REDACTED]")
	}
	return s
}

// HasSecret reports whether s looks like it contains a key or token.
// Useful for failing cassette saves loudly if a secret leaked into prompt text.
func HasSecret(s string) bool {
	for _, re := range keyPatterns {
		if re.MatchString(s) {
			return true
		}
	}
	return false
}

// RedactMap walks a flat string->string map.
func RedactMap(m map[string]string) {
	for k, v := range m {
		m[k] = Redact(v)
	}
	_ = strings.Builder{}
}
