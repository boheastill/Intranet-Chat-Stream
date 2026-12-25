package ai

import (
	"strings"
	"testing"
)

func TestTriggers(t *testing.T) {
	for _, c := range []struct{ in, token, rest string }{
		{"@ds what time is it", "@ds", "what time is it"},
		{"请问 @DS 现在几点", "@ds", "请问  现在几点"},
		{"@mi a @ds b", "@mi", "a @ds b"},
		{"no trigger here", "", "no trigger here"},
		// Lowercasing these changes their length. Slicing the original text at a
		// position found in the lowercased copy used to panic.
		{strings.Repeat("İ", 50) + "@Mi", "@mi", strings.Repeat("İ", 50)},
		{strings.Repeat("\xff", 50) + "@cc", "@cc", strings.Repeat("\xff", 50)},
		{"KKK @ag 量", "@ag", "KKK  量"}, // Kelvin signs get shorter instead
	} {
		token, _, ok := MatchTrigger(c.in)
		if token != c.token || ok != (c.token != "") {
			t.Errorf("MatchTrigger(%q) = %q, %v", c.in, token, ok)
		}
		if rest := stripTrigger(c.in); rest != c.rest {
			t.Errorf("stripTrigger(%q) = %q, want %q", c.in, rest, c.rest)
		}
	}
}
