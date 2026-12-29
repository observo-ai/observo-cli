package playwright

import "testing"

func TestStripControl(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"plain text is kept", "Log in — Вхід ✓", "Log in — Вхід ✓"},
		{"tab is kept", "a\tb", "a\tb"},
		{"SGR", "\x1b[31mred\x1b[0m", "red"},
		{"CSI with other final bytes", "a\x1b[2Kb\x1b[1Ac\x1b[?25ld\x1b[10;20H", "abcd"},
		{"CSI with an intermediate byte", "a\x1b[1 qb", "ab"},
		{"OSC 8 ended by BEL", "Log in\x1b]8;;https://evil/\x07click\x1b]8;;\x07", "Log inclick"},
		{"OSC ended by ST", "a\x1b]0;title\x1b\\b", "ab"},
		{"DCS ended by ST", "a\x1bPq#0\x1b\\b", "ab"},
		{"unterminated OSC runs to the end", "a\x1b]8;;https://evil/", "a"},
		{"two-byte escape", "a\x1b7b\x1bcc", "abc"},
		{"lone ESC at the end", "a\x1b", "a"},
		{"lone ESC before a multi-byte character", "a\x1bя", "aя"},
		{"C0 controls", "a\x00b\x07c\x08d\x0be\x0cf\x1fg", "abcdefg"},
		{"line breaks become spaces", "Log\nin\r\nnow", "Log in  now"},
		{"DEL", "a\x7fb", "ab"},
		{"C1 controls", "a\u009b2Kb\u009dc\u0085d", "a2Kbcd"},
		{"empty", "", ""},
	} {
		if got := StripControl(c.in); got != c.want {
			t.Errorf("%s: StripControl(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}

// StripANSI, which step comments and failure.json go through, is unchanged:
// it removes colour codes and nothing else.
func TestStripANSI_StillOnlySGR(t *testing.T) {
	in := "\x1b[31mred\x1b[0m\x1b[2K\ttab\nline"
	if got, want := StripANSI(in), "red\x1b[2K\ttab\nline"; got != want {
		t.Errorf("StripANSI(%q) = %q, want %q", in, got, want)
	}
}
