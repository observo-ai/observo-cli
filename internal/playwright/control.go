package playwright

import (
	"strings"
	"unicode/utf8"
)

// StripControl removes from text what a terminal would act on rather than
// print (OB-1159 review round 1 #2). Warnings now quote text an account
// member wrote in the dashboard (a shared step's action, a group's name), and
// they are printed to a CI log or a developer's terminal, where an OSC 8
// hyperlink or a cursor-up / erase-line sequence could spoof or hide earlier
// output. StripANSI takes out colour codes (SGR) only.
//
// Removed:
//   - every ESC-introduced sequence: CSI (ESC [, parameter bytes 0x30-0x3F,
//     intermediate bytes 0x20-0x2F, one final byte 0x40-0x7E: SGR and every
//     other final byte); OSC, DCS, SOS, PM and APC (ESC ] P X ^ _) up to
//     their terminator, BEL or ST (ESC \), or to the end of the text; any
//     other ESC with the one byte after it; a lone ESC at the end;
//   - every other C0 control except tab, and DEL. A line break (LF, CR) becomes
//     a space instead, so the words either side of it stay apart;
//   - the C1 controls U+0080-U+009F, which include the one-character forms of
//     CSI (U+009B) and OSC (U+009D).
//
// Printable text, tab and every other Unicode character are kept as they are.
func StripControl(s string) string {
	if !hasControl(s) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		c := s[i]
		if c == 0x1b {
			i = skipEscape(s, i)
			continue
		}
		if c < 0x80 {
			switch {
			case c == '\n' || c == '\r':
				b.WriteByte(' ')
			case c == '\t' || (c >= 0x20 && c != 0x7f):
				b.WriteByte(c)
			}
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r < 0x80 || r > 0x9f {
			b.WriteString(s[i : i+size])
		}
		i += size
	}
	return b.String()
}

func hasControl(s string) bool {
	for _, r := range s {
		if r < 0x20 && r != '\t' || r == 0x7f || r >= 0x80 && r <= 0x9f {
			return true
		}
	}
	return false
}

// skipEscape returns the index just past the escape sequence that starts at
// s[i] (an ESC).
func skipEscape(s string, i int) int {
	i++ // ESC
	if i >= len(s) {
		return i
	}
	switch s[i] {
	case '[': // CSI
		i++
		for i < len(s) && s[i] >= 0x20 && s[i] <= 0x3f {
			i++
		}
		if i < len(s) && s[i] >= 0x40 && s[i] <= 0x7e {
			i++
		}
		return i
	case ']', 'P', 'X', '^', '_': // OSC, DCS, SOS, PM, APC: to BEL or ST
		i++
		for i < len(s) {
			if s[i] == 0x07 {
				return i + 1
			}
			if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '\\' {
				return i + 2
			}
			i++
		}
		return i
	}
	if s[i] < 0x80 {
		return i + 1 // a two-byte escape (ESC 7, ESC c, ...)
	}
	return i // ESC before a multi-byte character: keep the character
}
