package playwright

import (
	"strings"
	"testing"
)

// The toolkit's normalisation (pw-run 8A): collapse, trim, cut to 120.
func TestNormalizeStepText(t *testing.T) {
	long := strings.Repeat("я", 130) // two bytes a rune: a byte cut stops at 60
	cases := []struct{ in, want string }{
		{"Log in", "Log in"},
		{"  Log \t in  ", "Log in"},
		{"Log\nin\r\n", "Log in"},
		{"Log\u2028in\u2029", "Log in"},       // JavaScript's \s takes the line separators
		{"Log\u00a0\u3000in\ufeff", "Log in"}, // and NBSP, ideographic space, BOM
		{"Log\u0085in", "Log\u0085in"},        // NEL is not \s in JavaScript
		{"", ""},
		{" \n\t ", ""},
		{long, strings.Repeat("я", 120)},
		// Trimmed before the cut: leading spaces do not eat the 120.
		{"   " + strings.Repeat("a", 120) + "b", strings.Repeat("a", 120)},
		// Collapsed before the cut: a run of spaces counts as one.
		{strings.Repeat("a", 60) + "      " + strings.Repeat("b", 70), strings.Repeat("a", 60) + " " + strings.Repeat("b", 59)},
		// The cut comes last, so it may leave a trailing space, on both
		// sides alike.
		{strings.Repeat("a", 119) + " b", strings.Repeat("a", 119) + " "},
	}
	for _, c := range cases {
		if got := NormalizeStepText(c.in); got != c.want {
			t.Errorf("NormalizeStepText(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// Every separator the path regex accepts is removed with the path.
func TestPreconditionTitleText_Separators(t *testing.T) {
	for _, title := range []string{
		"P1.2 Login", "P1.2: Login", "P1.2:Login", "P1.2. Login",
		"P1.2\tLogin", "  P1.2   Login  ", "P1.2:  Login",
	} {
		if got := PreconditionTitleText(title); got != "Login" {
			t.Errorf("PreconditionTitleText(%q) = %q, want Login", title, got)
		}
	}
	for title, want := range map[string]string{
		"P1.2":                             "",
		"P1.2.":                            "",
		"P1.2 P1.3 x":                      "P1.3 x", // only the prefix is a path
		"P1.2: : Login":                    ": Login",
		"P1.2 Log\nin":                     "Log in",
		"Prepare data":                     "Prepare data",
		"P1.2 " + strings.Repeat("x", 125): strings.Repeat("x", 120),
	} {
		if got := PreconditionTitleText(title); got != want {
			t.Errorf("PreconditionTitleText(%q) = %q, want %q", title, got, want)
		}
	}
}

func TestSnapshotRow_ExpectedText(t *testing.T) {
	for _, c := range []struct {
		row  SnapshotRow
		want string
	}{
		{SnapshotRow{Kind: "group", Name: " Log  in ", Action: "x"}, "Log in"},
		{SnapshotRow{Kind: "step", Action: "Open\nsign-in", Expected: "x"}, "Open sign-in"},
		{SnapshotRow{Kind: "step", Expected: "Code sent"}, "Code sent"},
	} {
		if got := c.row.ExpectedText(); got != c.want {
			t.Errorf("%+v: %q, want %q", c.row, got, c.want)
		}
	}
}

func TestPreconditionGroupOf(t *testing.T) {
	for in, want := range map[string]string{"P1": "P1", "P1.2": "P1", "P10.3.1": "P10"} {
		if got := PreconditionGroupOf(in); got != want {
			t.Errorf("PreconditionGroupOf(%q) = %q, want %q", in, got, want)
		}
	}
}

var checkSnapshot = []SnapshotRow{
	{Path: "P1", Kind: "group", Name: "Log in"},
	{Path: "P1.1", Kind: "step", Action: "Open sign-in"},
	{Path: "P1.2", Kind: "step", Action: "Refresh session"},
	{Path: "P2", Kind: "group", Name: "Seed basket"},
	{Path: "P2.1", Kind: "step", Action: "Add item"},
}

func occ(path, title string, hasSteps bool) PreconditionOccurrence {
	return PreconditionOccurrence{Path: path, Title: title, HasSteps: hasSteps}
}

func TestCheckPreconditionTitles(t *testing.T) {
	matching := []PreconditionOccurrence{
		occ("P1", "P1 Log in", true), occ("P1.1", "P1.1 Open sign-in", false),
		occ("P1.2", "P1.2: Refresh session", false),
		occ("P2", "P2:Seed basket", true), occ("P2.1", "P2.1. Add item", false),
	}
	if got := CheckPreconditionTitles(matching, checkSnapshot); len(got) != 0 {
		t.Errorf("matching titles: %+v", got)
	}

	reordered := append([]PreconditionOccurrence(nil), matching...)
	reordered[1], reordered[2] = occ("P1.1", "P1.1 Refresh session", false), occ("P1.2", "P1.2 Open sign-in", false)
	got := CheckPreconditionTitles(reordered, checkSnapshot)
	want := GroupMismatch{Group: "P1", First: TitleMismatch{Path: "P1.1", Title: "P1.1 Refresh session", Want: "Open sign-in", WantRaw: "Open sign-in"}}
	if len(got) != 1 || got[0].Group != want.Group || got[0].First != want.First || strings.Join(got[0].StepPaths, ",") != "P1.1,P1.2" {
		t.Errorf("reordered: %+v, want [%+v] with step paths P1.1,P1.2", got, want)
	}

	missing := append(append([]PreconditionOccurrence(nil), matching...), occ("P2.2", "P2.2 Pay", false))
	got = CheckPreconditionTitles(missing, checkSnapshot)
	if len(got) != 1 || got[0].Group != "P2" || !got[0].First.Missing || got[0].First.Path != "P2.2" {
		t.Errorf("a path the group lacks: %+v", got)
	}

	notAGroup := []PreconditionOccurrence{occ("P1.1", "P1.1 Open sign-in", true), occ("P1.1.1", "P1.1.1 x", false)}
	got = CheckPreconditionTitles(notAGroup, checkSnapshot)
	if len(got) != 1 || !got[0].First.NotAGroup || strings.Join(got[0].StepPaths, ",") != "P1.1.1" {
		t.Errorf("a wrapper where the snapshot has a step: %+v", got)
	}

	// A passed leaf at a group row is a mismatch, whatever its title: a step
	// wrapped into a group of the same name.
	got = CheckPreconditionTitles([]PreconditionOccurrence{occ("P1", "P1 Log in", false)}, checkSnapshot)
	if len(got) != 1 || !got[0].First.NotAStep || got[0].First.Want != "Log in" {
		t.Errorf("a passed leaf at a group row: %+v", got)
	}
	// A failed one is the helper that failed before any of its steps ran
	// (OB-1150), left to the server's refusal of the group path.
	failed := occ("P1", "P1 Log in", false)
	failed.Failed = true
	if got := CheckPreconditionTitles([]PreconditionOccurrence{failed}, checkSnapshot); len(got) != 0 {
		t.Errorf("a failed leaf at a group row: %+v", got)
	}

	// A group the snapshot does not have is left to the server.
	if got := CheckPreconditionTitles([]PreconditionOccurrence{occ("P3.1", "P3.1 anything", false)}, checkSnapshot); len(got) != 0 {
		t.Errorf("a group not in the snapshot: %+v", got)
	}
	if got := CheckPreconditionTitles(reordered, nil); len(got) != 0 {
		t.Errorf("no snapshot at all: %+v", got)
	}
}

// The planner records every P-step, wrappers and repeats included.
func TestPlanSteps_RecordsOccurrences(t *testing.T) {
	plan := PlanSteps([]TestStep{
		{Title: "P1 Log in", Steps: []TestStep{{Title: "P1.1 Open"}, {Title: "P2.1 Other"}}},
		{Title: "Main", Steps: []TestStep{{Title: "P1.1 Open again"}}},
	})
	want := []PreconditionOccurrence{
		occ("P1", "P1 Log in", true), occ("P1.1", "P1.1 Open", false),
		occ("P2.1", "P2.1 Other", false), occ("P1.1", "P1.1 Open again", false),
	}
	if len(plan.Occurrences) != len(want) {
		t.Fatalf("occurrences = %+v", plan.Occurrences)
	}
	for i := range want {
		if plan.Occurrences[i] != want[i] {
			t.Errorf("occurrence %d = %+v, want %+v", i, plan.Occurrences[i], want[i])
		}
	}
	if got := PlanStepsByNumber([]TestStep{{Title: "P1 x"}}); len(got.Occurrences) != 0 {
		t.Errorf("--no-precondition-paths records none: %+v", got.Occurrences)
	}
}

// A helper run twice is one set of steps: its wrapper is not a step, and a
// step that differs both times is one path.
func TestCheckPreconditionTitles_StepPathsAreDistinctSteps(t *testing.T) {
	twice := []PreconditionOccurrence{
		occ("P1", "P1 Log on", true), occ("P1.1", "P1.1 Open sign-in", false), occ("P1.2", "P1.2 Refresh", false),
		occ("P1", "P1 Log on", true), occ("P1.1", "P1.1 Open sign-in", false), occ("P1.2", "P1.2 Refresh", false),
	}
	got := CheckPreconditionTitles(twice, checkSnapshot)
	if len(got) != 1 || got[0].First.Path != "P1" || strings.Join(got[0].StepPaths, ",") != "P1.2" {
		t.Errorf("got %+v, want P1 first, step paths [P1.2]", got)
	}
}
