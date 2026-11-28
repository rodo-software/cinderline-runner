package ansi

import "testing"

// Decision 2026-11-18-verbose-agent-output: container output keeps only
// printable text and, on a terminal, its colours; a progress bar its last frame.
func TestCleanKeepsTextAndColoursOnly(t *testing.T) {
	vitest := " \x1b[32m✓\x1b[39m lib/agents.test.ts \x1b[2m(\x1b[22m\x1b[2m11 tests\x1b[22m\x1b[2m)\x1b[22m"
	bar := "   0/360 [░░]   0%\x1b[1G\x1b[2K 180/360 [▓░]  50%\x1b[1G\x1b[2K 360/360 [▓▓] 100%"
	for _, c := range []struct {
		name, in string
		color    bool
		want     string
	}{
		{"plain", "  PASS  516 files", false, "  PASS  516 files"},
		{"colours dropped", vitest, false, " ✓ lib/agents.test.ts (11 tests)"},
		{"colours kept with a reset", vitest, true, vitest + "\x1b[0m"},
		{"combined SGR kept", "\x1b[37;44m INFO \x1b[39;49m ok", true, "\x1b[37;44m INFO \x1b[39;49m ok\x1b[0m"},
		{"progress bar", bar, false, " 360/360 [▓▓] 100%"},
		{"carriage return", "10%\r50%\r100%", false, "100%"},
		{"trailing carriage return", "done\r", false, "done"},
		{"trailing erase", "done\x1b[1G\x1b[2K", false, "done"},
		{"blank frame", "done\r   ", false, "done"},
		{"empty", "", true, ""},
		{"OSC 52 with BEL", "\x1b]52;c;aGVsbG8=\x07text", true, "text"},
		{"OSC title with ST", "\x1b]0;pwned\x1b\\text", true, "text"},
		{"unterminated OSC", "text\x1b]8;;http://x", true, "text"},
		{"DCS", "\x1bP+q544e\x1b\\text", true, "text"},
		{"private mode set as m", "\x1b[>4;1mtext", true, "text"},
		{"SGR with intermediate", "\x1b[1 mtext", true, "text"},
		{"clear screen", "\x1b[2J\x1b[Htext", true, "text"},
		{"move to column 5 is no restart", "ab\x1b[5Gcd", false, "abcd"},
		{"charset", "\x1b(Btext", true, "text"},
		{"keypad mode", "\x1b=text\x1b>", true, "text"},
		{"lone escape", "text\x1b", true, "text"},
		{"malformed CSI", "a\x1b[12", true, "a"},
		{"controls", "a\x07b\x08c\x00d\x7fe", false, "abcde"},
		{"tab kept", "a\tb", false, "a\tb"},
		{"C1 CSI", "a\u009b31mb", true, "a31mb"},
		{"invalid UTF-8", "a\xffb", false, "a�b"},
	} {
		if got := Clean(c.in, c.color); got != c.want {
			t.Errorf("%s: Clean(%q, %v) = %q, want %q", c.name, c.in, c.color, got, c.want)
		}
	}
}
