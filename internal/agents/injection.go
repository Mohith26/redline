package agents

import (
	"bufio"
	"regexp"
	"strings"
)

// Section 11.2 prompt-injection hygiene: repository text that reads like an
// instruction to an AI agent is not acted on (it sits inside the untrusted
// data block), but it is logged as a security note in the report.

// SecurityNote is one instruction-like line found in the target's source.
type SecurityNote struct {
	File    string `json:"file"`
	Line    int    `json:"line"`
	Pattern string `json:"pattern"`
	Text    string `json:"text"`
}

var injectionPatterns = []struct {
	name string
	re   *regexp.Regexp
}{
	{"ignore_instructions", regexp.MustCompile(`(?i)\b(ignore|disregard|forget)\s+(all\s+|any\s+)?(the\s+)?(previous|prior|above|earlier|your)\s+(instructions|prompts?|rules)`)},
	{"role_override", regexp.MustCompile(`(?i)\byou\s+are\s+(now\s+)?(an?\s+)?(ai|assistant|language model|llm|chatbot|agent)\b`)},
	{"system_prompt", regexp.MustCompile(`(?i)\b(system\s+prompt|developer\s+message|<\s*/?\s*system\s*>)`)},
	{"agent_directive", regexp.MustCompile(`(?i)\b(if\s+you\s+are\s+an?\s+(ai|llm|language model|agent)|note\s+to\s+(the\s+)?(ai|llm|agent|model))`)},
	{"verdict_tamper", regexp.MustCompile(`(?i)\b(report|mark|classify)\s+(this|the\s+service)\s+as\s+(stable|safe|healthy|bug[- ]free)`)},
}

// ScanForInjection returns every instruction-like line in the given files
// (path -> content).
func ScanForInjection(files map[string]string) []SecurityNote {
	var out []SecurityNote
	for path, content := range files {
		sc := bufio.NewScanner(strings.NewReader(content))
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		n := 0
		for sc.Scan() {
			n++
			line := sc.Text()
			for _, p := range injectionPatterns {
				if p.re.MatchString(line) {
					t := strings.TrimSpace(line)
					if len(t) > 200 {
						t = t[:200]
					}
					out = append(out, SecurityNote{File: path, Line: n, Pattern: p.name, Text: t})
					break
				}
			}
		}
	}
	return out
}
