package llm

import (
	"regexp"
	"strings"
)

// highConfidence are shapes that are almost surely real credentials: provider
// key prefixes and PEM private keys. A prompt containing one is refused.
var highConfidence = []*regexp.Regexp{
	regexp.MustCompile(`sk-ant-[A-Za-z0-9_\-]{20,}`),         // Anthropic
	regexp.MustCompile(`sk-[A-Za-z0-9_\-]{20,}`),             // OpenAI
	regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]{30,}`),         // GitHub
	regexp.MustCompile(`AIza[0-9A-Za-z_\-]{20,}`),            // Google
	regexp.MustCompile(`AKIA[0-9A-Z]{16}`),                   // AWS access key
	regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`), // PEM
}

// assignedSecret is a secret-looking assignment ("password: x", "token=y").
// Only the value is redacted; the field name stays, because real code
// (`Passwd: s.Password,`) must remain readable to the agents.
var assignedSecret = regexp.MustCompile(`(?i)\b(password|passwd|secret|token)(\s*[:=]\s*)("[^"\n]*"|'[^'\n]*'|[^\s"'&,;)]+)`)

// keyPatterns is kept for callers that test "anything secret-like".
var keyPatterns = append(append([]*regexp.Regexp{}, highConfidence...), assignedSecret)

// RedactValues replaces high-confidence secrets entirely and the values of
// secret-looking assignments with [REDACTED]; it returns the count.
func RedactValues(s string) (string, int) {
	n := 0
	for _, re := range highConfidence {
		s = re.ReplaceAllStringFunc(s, func(string) string { n++; return "[REDACTED]" })
	}
	s = assignedSecret.ReplaceAllStringFunc(s, func(m string) string {
		sub := assignedSecret.FindStringSubmatch(m)
		if sub[3] == "[REDACTED]" || strings.Trim(sub[3], `"'`) == "" {
			return m
		}
		n++
		return sub[1] + sub[2] + "[REDACTED]"
	})
	return s, n
}

// Redact returns a copy with secret-like substrings replaced.
func Redact(s string) string {
	out, _ := RedactValues(s)
	return out
}

// HasHighConfidenceSecret reports a real-looking credential (key prefix or
// PEM block). Prompts with one are refused rather than redacted.
func HasHighConfidenceSecret(s string) bool {
	for _, re := range highConfidence {
		if re.MatchString(s) {
			return true
		}
	}
	return false
}

// HasSecret reports whether s looks like it contains a key or token
// (high-confidence or an assigned secret-looking value).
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
