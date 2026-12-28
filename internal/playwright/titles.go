package playwright

import (
	"strings"
	"unicode/utf8"
)

// OB-1159: a P-step's path is a position in the run case's Preconditions
// snapshot, and a position names a different step once the group is edited
// (a step inserted, moved or removed) while the test is not. So before a
// P-step status is sent, the step's title is compared with the text of the
// snapshot row at its path.
//
// The comparison is the one the toolkit's `pw-run` skill makes for the same
// writeback (observo-ai/observo-qa-toolkit, skills/pw-run/SKILL.md, section
// "8A. Shared step writeback (P-steps)", lines 290-293 at 5272165), on titles
// that its `pw-generate` skill writes (skills/pw-generate/SKILL.md line 288):
//
//   - text of a P-step = its title with the whole P-path match removed (the
//     path and whichever separator the regex accepted: a space, '.' plus a
//     space, or ':'), then normalised;
//   - expected text of a snapshot row = its name (group) or its action (step;
//     expected when action is empty), normalised the same way;
//   - normalised = collapse every whitespace run to one space, trim both ends,
//     then cut to 120 characters. Whitespace is JavaScript's \s, which takes in
//     line breaks and U+2028 / U+2029 (the toolkit says so in so many words).
//
// The toolkit is a written spec, not code, and says "characters" without a
// unit. The cut here is 120 Unicode code points (runes): never inside a UTF-8
// sequence, and the same count the generator sees for text in Cyrillic or any
// other script outside ASCII, where a byte cut would stop at 40-60 letters.
// It differs from a JavaScript UTF-16 cut only for text with characters
// outside the BMP (emoji) before position 120.

// titleTextMax is the toolkit's cut, in runes.
const titleTextMax = 120

// isJSWhitespace is JavaScript's \s: WhiteSpace and LineTerminator of
// ECMA-262 (tab, LF, VT, FF, CR, space, NBSP, U+1680, U+2000-U+200A, U+2028,
// U+2029, U+202F, U+205F, U+3000, U+FEFF). Not unicode.IsSpace, which also
// takes U+0085 and leaves out U+FEFF.
func isJSWhitespace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0x00A0, 0x1680,
		0x2028, 0x2029, 0x202F, 0x205F, 0x3000, 0xFEFF:
		return true
	}
	return r >= 0x2000 && r <= 0x200A
}

// NormalizeStepText is the toolkit's normalisation: collapse every whitespace
// run to one space, trim both ends, then cut to 120 runes, in that order.
func NormalizeStepText(s string) string {
	var b strings.Builder
	inSpace := false
	for _, r := range s {
		if isJSWhitespace(r) {
			inSpace = true
			continue
		}
		if inSpace && b.Len() > 0 {
			b.WriteByte(' ')
		}
		inSpace = false
		b.WriteRune(r)
	}
	// Leading whitespace wrote nothing and trailing whitespace is never
	// flushed, so the collapsed text is already trimmed.
	out := b.String()
	if utf8.RuneCountInString(out) <= titleTextMax {
		return out
	}
	n := 0
	for i := range out {
		if n == titleTextMax {
			return out[:i]
		}
		n++
	}
	return out
}

// PreconditionTitleText is the text of a P-step's title: the title without
// its path prefix and the separator after it, normalised. "P1.2 Log in",
// "P1.2. Log in", "P1.2: Log in" and "P1.2:Log in" all give "Log in". A title
// that is not a P-step title is normalised whole.
func PreconditionTitleText(title string) string {
	t := strings.TrimLeft(title, " \t") // as PreconditionPath reads it
	if loc := preconditionTitleRE.FindStringIndex(t); loc != nil {
		t = t[loc[1]:]
	}
	return NormalizeStepText(t)
}

// PreconditionOccurrence is one P-step the planner met in a test's step tree,
// whether it is sent or not: the title check needs the group wrappers too.
type PreconditionOccurrence struct {
	Path  string
	Title string
	// HasSteps: a P-step under its own path sits inside it, so it is a
	// group wrapper (P1 around P1.2).
	HasSteps bool
	// Failed: the step has an error.
	Failed bool
}

// SnapshotRow is one row of a run case's Preconditions snapshot
// (RunCasePreconditionStep on the server), as far as the check reads it.
type SnapshotRow struct {
	Path     string
	Kind     string // "group" | "step"
	Name     string // kind group
	Action   string // kind step
	Expected string // kind step
}

// expectedRaw is the row's text ExpectedText normalises.
func (r SnapshotRow) expectedRaw() string {
	if r.Kind == "group" {
		return r.Name
	}
	if r.Action == "" {
		return r.Expected
	}
	return r.Action
}

// ExpectedText is the text a P-step titled for this row carries: the name of
// a group, the action of a step, or its expected result when the action is
// empty. The toolkit falls back on an empty action, not on one that is only
// whitespace, and so does this.
func (r SnapshotRow) ExpectedText() string {
	return NormalizeStepText(r.expectedRaw())
}

// PreconditionGroupOf is the top-level group a path belongs to: "P1" for P1,
// P1.2 and P1.2.3.
func PreconditionGroupOf(path string) string {
	if i := strings.IndexByte(path, '.'); i >= 0 {
		return path[:i]
	}
	return path
}

// TitleMismatch is the first P-step of a group whose title does not match the
// snapshot.
type TitleMismatch struct {
	Path  string
	Title string // the test step's title, as it was
	Want  string // the snapshot row's expected text; "" when Missing
	// WantRaw is that text as the snapshot has it, before normalising: what
	// a warning quotes, so the redactor sees its lines as they are.
	WantRaw string
	// Missing: the group is in the snapshot, but has no row at this path.
	Missing bool
	// NotAGroup: the test has P-steps under this one, while the snapshot
	// row at its path is a step.
	NotAGroup bool
	// NotAStep: the mirror of NotAGroup: the test has a step here, with no
	// P-step under it, while the snapshot row at its path is a group (a step
	// wrapped into a group of the same name).
	NotAStep bool
}

// GroupMismatch is one top-level group whose P-step results must not be sent.
type GroupMismatch struct {
	Group string // P1
	First TitleMismatch
	// StepPaths is the distinct paths of the group's steps (P-steps with no
	// P-step under them) that did not match, in the order met: a step run
	// twice is one path, and a group wrapper is not a step. What the
	// warning counts beside the step results it withholds, which are
	// counted the same way.
	StepPaths []string
}

// CheckPreconditionTitles compares every P-step occurrence with the snapshot
// row at its path and returns the groups that have a mismatch, in the order
// the test met them.
//
// The unit skipped is the TOP-LEVEL group (P1 for a mismatch at P1.2.3), not
// the innermost one. A mismatch says the helper that wrote the titles is out
// of step with the snapshot, and the top-level group is what a case's
// Preconditions is a list of: the groups are inserted, reordered and removed
// as top-level groups, and a top-level helper calls the helpers of its nested
// groups, so whether a nested group is stale or only moved cannot be told
// from below. The toolkit is narrower in one place, a mismatched leaf skips
// only itself (pw-run 8A); this follows the ticket's rule instead, because an
// inserted step shifts every position after it in the group, and the
// positions before it are no evidence that the rest is current. A step not
// sent costs a warning and a re-import; a step sent to the wrong position
// costs a wrong status nobody is told about.
//
// A group the snapshot has no row of at all is not checked: no status can
// land on a wrong step there, and the server already answers each path with
// "precondition step not found" (an older server, whose run case carries no
// snapshot, with "unsupported"). Within a group the snapshot has, a path it
// does not have is a mismatch: the group has fewer steps than the test.
func CheckPreconditionTitles(occs []PreconditionOccurrence, rows []SnapshotRow) []GroupMismatch {
	byPath := make(map[string]SnapshotRow, len(rows))
	inSnapshot := map[string]bool{}
	for _, r := range rows {
		byPath[r.Path] = r
		inSnapshot[PreconditionGroupOf(r.Path)] = true
	}
	var out []GroupMismatch
	at := map[string]int{}
	stepSeen := map[string]bool{}
	for _, o := range occs {
		g := PreconditionGroupOf(o.Path)
		if !inSnapshot[g] {
			continue
		}
		m, ok := mismatchOf(o, byPath)
		if !ok {
			continue
		}
		i, seen := at[g]
		if !seen {
			i = len(out)
			at[g] = i
			out = append(out, GroupMismatch{Group: g, First: m})
		}
		if !o.HasSteps && !stepSeen[o.Path] {
			stepSeen[o.Path] = true
			out[i].StepPaths = append(out[i].StepPaths, o.Path)
		}
	}
	return out
}

func mismatchOf(o PreconditionOccurrence, byPath map[string]SnapshotRow) (TitleMismatch, bool) {
	m := TitleMismatch{Path: o.Path, Title: o.Title}
	row, ok := byPath[o.Path]
	if !ok {
		m.Missing = true
		return m, true
	}
	m.Want, m.WantRaw = row.ExpectedText(), row.expectedRaw()
	if o.HasSteps && row.Kind != "group" {
		m.NotAGroup = true
		return m, true
	}
	// A FAILED step at a group row is not a mismatch: it is how a group
	// helper that failed before any of its steps ran looks in results.json
	// (OB-1150), and the server's refusal of the group path names it. It
	// sends nothing wrong either way: the server refuses a write to a group.
	if !o.HasSteps && !o.Failed && row.Kind == "group" {
		m.NotAStep = true
		return m, true
	}
	return m, PreconditionTitleText(o.Title) != m.Want
}
