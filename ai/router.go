package ai

import "strings"

// route maps a message trigger token to a target backend name.
type route struct {
	token   string
	backend string
}

// triggers is the trigger→backend routing table — the single source of truth
// shared by the pipeline (which wakes on any of these tokens) and the template
// backend (which routes by them).
//
//   - @ds → DeepSeek
//   - @mi → MiMo
//   - @ag → placeholder (no agent backend yet; falls back to DeepSeek)
//   - @cc → legacy trigger, now an alias that defaults to MiMo
//
// Tokens are distinct (none is a substring of another), so when several appear
// in one message the one nearest the start of the text wins (see MatchTrigger).
var triggers = []route{
	{"@ds", "deepseek"},
	{"@mi", "mimo"},
	{"@ag", "deepseek"},
	{"@cc", "mimo"},
}

// TriggerTokens returns all recognized trigger tokens (for logging / wake-up).
func TriggerTokens() []string {
	tokens := make([]string, len(triggers))
	for i, r := range triggers {
		tokens[i] = r.token
	}
	return tokens
}

// lowerASCII lowercases A-Z and nothing else. Unlike strings.ToLower it never
// changes the length of s, so a position in the result is valid in s as well.
// (ToLower turns "İ", or any invalid byte, into more bytes than it had; slicing
// the original at such a position crashed the whole service.)
func lowerASCII(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// findTrigger returns the trigger that appears earliest in content and its
// position, or -1 if there is none. Matching is case-insensitive.
func findTrigger(content string) (pos int, found route) {
	lower := lowerASCII(content)
	pos = -1
	for _, r := range triggers {
		if i := strings.Index(lower, r.token); i >= 0 && (pos == -1 || i < pos) {
			pos, found = i, r
		}
	}
	return pos, found
}

// MatchTrigger returns the token and backend for the trigger that appears
// earliest in content, and whether any trigger was present.
func MatchTrigger(content string) (token, backend string, ok bool) {
	pos, r := findTrigger(content)
	return r.token, r.backend, pos >= 0
}

// stripTrigger removes the earliest trigger token from content and returns the
// remaining text, trimmed. If no trigger is present the trimmed content is returned.
func stripTrigger(content string) string {
	pos, r := findTrigger(content)
	if pos < 0 {
		return strings.TrimSpace(content)
	}
	return strings.TrimSpace(content[:pos] + content[pos+len(r.token):])
}
