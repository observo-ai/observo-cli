package playwright

import (
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestPreconditionPath_RecognisesPathPrefixes(t *testing.T) {
	cases := map[string]string{
		"P1 Login and token":      "P1",
		"P1.2 Refresh token":      "P1.2",
		"P10.3.1 Deep step":       "P10.3.1",
		"P1.2: Refresh token":     "P1.2",
		"P1.2:Refresh token":      "P1.2",
		"P1.2. Refresh token":     "P1.2",
		"P1.2\tRefresh token":     "P1.2",
		"P1.2":                    "P1.2",
		"P7.":                     "P7",
		"  P3 leading whitespace": "P3",
		"P2 — Login":              "P2",
	}
	for title, want := range cases {
		got, ok := PreconditionPath(title)
		if !ok || got != want {
			t.Errorf("PreconditionPath(%q) = %q, %v; want %q, true", title, got, ok, want)
		}
	}
}

func TestPreconditionPath_LeavesOrdinaryTitlesAlone(t *testing.T) {
	for _, title := range []string{
		"Prepare data",
		"P2P transfer",
		"PR review",
		"P1-2 transfer",
		"P1,2 transfer",
		"P1a login",
		"P 1 login",
		"p1.2 refresh token", // lower case is prose, not a path
		"Step P1.2 refresh",  // anchored at the start
		"P0 zero",
		"P01 leading zero",
		"P1.0 zero position",
		"P1..2 double dot",
		"P1.2.x",
		"P",
		"",
		"Login",
		"1 Login",
	} {
		if got, ok := PreconditionPath(title); ok {
			t.Errorf("PreconditionPath(%q) = %q, true; want an ordinary title", title, got)
		}
	}
}

func step(title string, children ...TestStep) TestStep {
	return TestStep{Title: title, Category: "test.step", Steps: children}
}

func failed(s TestStep, msg string) TestStep {
	s.Error = &PWError{Message: msg}
	return s
}

// Regression: with no path-titled step anywhere, the numbering is the one
// run import used before OB-1150 — every top-level test.step in order, nested
// test.steps and other categories not numbered — and nothing goes to a path.
func TestPlanSteps_WithoutPathsNumbersTopLevelStepsAsBefore(t *testing.T) {
	steps := []TestStep{
		{Title: "Before Hooks", Category: "hook", Steps: []TestStep{step("seed db")}},
		step("Prepare data", step("nested, not numbered")),
		{Title: "expect.toBe", Category: "expect"},
		failed(step("P2P transfer"), "boom"),
		step("Check balance"),
	}
	plan := PlanSteps(steps)
	want := []MainStepResult{
		{StepResult: StepResult{Title: "Prepare data", Status: "passed"}, Index: 1},
		{StepResult: StepResult{Title: "P2P transfer", Status: "failed", Comment: "boom"}, Index: 2},
		{StepResult: StepResult{Title: "Check balance", Status: "passed"}, Index: 3},
	}
	if !reflect.DeepEqual(plan.Main, want) {
		t.Errorf("main steps:\n got %+v\nwant %+v", plan.Main, want)
	}
	if len(plan.Precondition) != 0 {
		t.Errorf("no title is a path, yet P-steps were planned: %+v", plan.Precondition)
	}
}

func TestPlanSteps_SplitsPathStepsFromNumberedSteps(t *testing.T) {
	steps := []TestStep{
		// A group helper: its own step is a container, its steps are reported.
		step("P1 Login and token",
			step("P1.1 Open sign-in"),
			failed(step("P1.2 Refresh token", step("click refresh")), "token expired"),
		),
		step("Open cart"),
		// A leaf P-step at the top level: reported, takes no number.
		step("P2 Seed basket"),
		// A helper called inside a numbered step.
		step("Checkout", step("fill form"), step("P3.1 Accept terms")),
		// A helper in a hook.
		{Title: "Before Hooks", Category: "hook", Steps: []TestStep{step("P4.1 Warm cache")}},
		// An expect titled like a path is not a user step.
		{Title: "P5 looks like a path", Category: "expect"},
		step("Pay"),
	}
	plan := PlanSteps(steps)

	wantMain := []MainStepResult{
		{StepResult: StepResult{Title: "Open cart", Status: "passed"}, Index: 1},
		{StepResult: StepResult{Title: "Checkout", Status: "passed"}, Index: 2},
		{StepResult: StepResult{Title: "Pay", Status: "passed"}, Index: 3},
	}
	if !reflect.DeepEqual(plan.Main, wantMain) {
		t.Errorf("main steps:\n got %+v\nwant %+v", plan.Main, wantMain)
	}
	wantPre := []PreconditionStepResult{
		{StepResult: StepResult{Title: "P1.1 Open sign-in", Status: "passed"}, Path: "P1.1"},
		{StepResult: StepResult{Title: "P1.2 Refresh token", Status: "failed", Comment: "token expired"}, Path: "P1.2"},
		{StepResult: StepResult{Title: "P2 Seed basket", Status: "passed"}, Path: "P2"},
		{StepResult: StepResult{Title: "P3.1 Accept terms", Status: "passed"}, Path: "P3.1"},
		{StepResult: StepResult{Title: "P4.1 Warm cache", Status: "passed"}, Path: "P4.1"},
	}
	if !reflect.DeepEqual(plan.Precondition, wantPre) {
		t.Errorf("P-steps:\n got %+v\nwant %+v", plan.Precondition, wantPre)
	}
}

// A container's P-descendants may sit under non-P steps of the helper.
func TestPlanSteps_ContainerFindsPathStepsBelowOrdinarySteps(t *testing.T) {
	plan := PlanSteps([]TestStep{
		step("P1 Login", step("wrapper", step("P1.1 Open sign-in"))),
	})
	if len(plan.Precondition) != 1 || plan.Precondition[0].Path != "P1.1" {
		t.Errorf("want only P1.1 reported, got %+v", plan.Precondition)
	}
}

func TestPlanSteps_RepeatedPathIsSentOnceAndFailureWins(t *testing.T) {
	plan := PlanSteps([]TestStep{
		step("P1.1 Login"),
		step("Do thing"),
		failed(step("P1.1 Login"), "second login failed"),
		failed(step("P1.1 Login"), "third"),
		step("P1.1 Login"),
	})
	want := []PreconditionStepResult{
		{StepResult: StepResult{Title: "P1.1 Login", Status: "failed", Comment: "second login failed"}, Path: "P1.1"},
	}
	if !reflect.DeepEqual(plan.Precondition, want) {
		t.Errorf("got %+v want %+v", plan.Precondition, want)
	}
	if len(plan.Main) != 1 || plan.Main[0].Index != 1 {
		t.Errorf("main: %+v", plan.Main)
	}
}

// realSpecSteps loads the steps of one spec from the report Playwright 1.60.0's
// own JSON reporter wrote (testdata/results-real-psteps.json, from
// testdata/results-real-psteps.spec.js run with --reporter=json, local paths
// rewritten to /work/e2e). Its steps carry no "category" key.
func realSpecSteps(t *testing.T, title string) []TestStep {
	t.Helper()
	fh, err := os.Open("testdata/results-real-psteps.json")
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	r, err := ParseResults(fh)
	if err != nil {
		t.Fatal(err)
	}
	var steps []TestStep
	found := false
	r.IterTests(func(_ []string, spec *Spec) {
		if spec.Title == title {
			found = true
			steps = spec.Tests[0].FinalResult().Steps
		}
	})
	if !found {
		t.Fatalf("spec %q not in fixture", title)
	}
	return steps
}

func TestRealReport_StepsCarryNoCategory(t *testing.T) {
	var walk func([]TestStep) int
	walk = func(steps []TestStep) int {
		n := 0
		for _, s := range steps {
			if s.Category != "" {
				t.Errorf("step %q has category %q; the real reporter writes none", s.Title, s.Category)
			}
			n += 1 + walk(s.Steps)
		}
		return n
	}
	if n := walk(realSpecSteps(t, "OB-7 checkout")); n != 9 {
		t.Errorf("want the 9 test.steps of OB-7 (hook step and expects dropped by the reporter), got %d", n)
	}
}

func titlesAndIndexes(main []MainStepResult) []string {
	var out []string
	for _, m := range main {
		out = append(out, fmt.Sprintf("%d %s %s", m.Index, m.Title, m.Status))
	}
	return out
}

func TestRealReport_MainStepsNumberedAndPathStepsFound(t *testing.T) {
	plan := PlanSteps(realSpecSteps(t, "OB-7 checkout"))
	wantMain := []string{"1 Open cart passed", "2 P2P transfer passed", "3 Checkout passed", "4 Pay failed"}
	if got := titlesAndIndexes(plan.Main); !reflect.DeepEqual(got, wantMain) {
		t.Errorf("main:\n got %v\nwant %v", got, wantMain)
	}
	var paths []string
	for _, p := range plan.Precondition {
		paths = append(paths, p.Path+" "+p.Status)
	}
	// P3.1 ran in beforeEach: the JSON reporter drops hook steps.
	wantPaths := []string{"P1.1 passed", "P1.2 passed", "P2.1 passed"}
	if !reflect.DeepEqual(paths, wantPaths) {
		t.Errorf("P-steps:\n got %v\nwant %v", paths, wantPaths)
	}
	if len(plan.Warnings) != 0 {
		t.Errorf("warnings: %v", plan.Warnings)
	}
}

func TestRealReport_ByNumberNumbersEveryTopLevelStep(t *testing.T) {
	plan := PlanStepsByNumber(realSpecSteps(t, "OB-7 checkout"))
	want := []string{"1 P1 Login and token passed", "2 Open cart passed", "3 P2P transfer passed", "4 Checkout passed", "5 Pay failed"}
	if got := titlesAndIndexes(plan.Main); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v want %v", got, want)
	}
	if len(plan.Precondition) != 0 {
		t.Errorf("by number sends nothing by path: %v", plan.Precondition)
	}
}

func TestRealReport_GroupFailingInItsOwnBodyIsAWarning(t *testing.T) {
	plan := PlanSteps(realSpecSteps(t, "OB-8 group fails in its own body"))
	if len(plan.Precondition) != 1 || plan.Precondition[0].Path != "P1.1" || plan.Precondition[0].Status != "passed" {
		t.Errorf("P-steps: %+v", plan.Precondition)
	}
	if len(plan.Warnings) != 1 || !strings.Contains(plan.Warnings[0], "step group P1 failed outside its steps") {
		t.Fatalf("warnings: %q", plan.Warnings)
	}
	if strings.Contains(plan.Warnings[0], "\x1b") {
		t.Errorf("warning keeps terminal colour codes: %q", plan.Warnings[0])
	}
}

func TestRealReport_GroupFailingBeforeItsStepsLooksLikeALeaf(t *testing.T) {
	plan := PlanSteps(realSpecSteps(t, "OB-9 group fails before its steps"))
	if len(plan.Precondition) != 1 || plan.Precondition[0].Path != "P1" || plan.Precondition[0].Status != "failed" {
		t.Errorf("P-steps: %+v", plan.Precondition)
	}
}

func TestPlanSteps_GroupFailureCarriedByAStepIsNoWarning(t *testing.T) {
	plan := PlanSteps([]TestStep{
		failed(step("P1 Login", step("P1.1 Open"), failed(step("P1.2 Submit"), "boom")), "boom"),
	})
	if len(plan.Warnings) != 0 {
		t.Errorf("the failure is on P1.2; warnings: %v", plan.Warnings)
	}
}

// A P-step only becomes a group through a path under its own: P1 calling a
// P2 helper is still the leaf P1, and P2 is sent too.
func TestPlanSteps_UnrelatedInnerPathDoesNotMakeAGroup(t *testing.T) {
	plan := PlanSteps([]TestStep{
		failed(step("P1 Seed data", step("P2 Login")), "seed failed"),
		step("P3 Outer", step("P3.1 Inner", step("P4 Other"))),
	})
	var got []string
	for _, p := range plan.Precondition {
		got = append(got, p.Path+" "+p.Status)
	}
	want := []string{"P1 failed", "P2 passed", "P3.1 passed", "P4 passed"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v want %v", got, want)
	}
}

// A path that is a group in one occurrence is a group for the whole test,
// whichever came first; a failed leaf occurrence of it becomes a warning.
func TestPlanSteps_LeafAndGroupOccurrencesOfOnePathAgreeInEitherOrder(t *testing.T) {
	leaf := failed(step("P1 Setup"), "setup failed")
	group := step("P1 Login", step("P1.1 Open"))
	for name, steps := range map[string][]TestStep{
		"leaf first":  {leaf, group},
		"group first": {group, leaf},
	} {
		plan := PlanSteps(steps)
		if len(plan.Precondition) != 1 || plan.Precondition[0].Path != "P1.1" {
			t.Errorf("%s: P-steps %+v, want only P1.1", name, plan.Precondition)
		}
		if len(plan.Warnings) != 1 || !strings.Contains(plan.Warnings[0], "P1 is a step group in this test") {
			t.Errorf("%s: warnings %q", name, plan.Warnings)
		}
	}
}

// A category that is present is honoured: an expect titled like a path is
// not a step, and a hook node is searched for P-steps.
func TestPlanSteps_PresentCategoriesStillHonoured(t *testing.T) {
	plan := PlanSteps([]TestStep{
		{Title: "P5 looks like a path", Category: "expect"},
		{Title: "Before Hooks", Category: "hook", Steps: []TestStep{{Title: "P4.1 Warm cache"}}},
		{Title: "Do it"},
	})
	if got := titlesAndIndexes(plan.Main); !reflect.DeepEqual(got, []string{"1 Do it passed"}) {
		t.Errorf("main: %v", got)
	}
	if len(plan.Precondition) != 1 || plan.Precondition[0].Path != "P4.1" {
		t.Errorf("P-steps: %+v", plan.Precondition)
	}
}

func TestStripANSI(t *testing.T) {
	in := "Error: \x1b[2mexpect(\x1b[22m\x1b[31mreceived\x1b[39m) \x1b[1;31mx\x1b[0m"
	if got, want := StripANSI(in), "Error: expect(received) x"; got != want {
		t.Errorf("got %q want %q", got, want)
	}
}

func TestPlanSteps_SiblingSubPathMakesAGroupInEitherOrder(t *testing.T) {
	for name, steps := range map[string][]TestStep{
		"parent first": {step("P1 Login"), step("P1.2 Refresh")},
		"child first":  {step("P1.2 Refresh"), step("P1 Login")},
		"grandchild":   {step("P1 Login"), step("P1.2.1 Deep")},
	} {
		plan := PlanSteps(steps)
		for _, p := range plan.Precondition {
			if p.Path == "P1" {
				t.Errorf("%s: P1 sent as a leaf: %+v", name, plan.Precondition)
			}
		}
		if len(plan.Precondition) != 1 {
			t.Errorf("%s: %+v", name, plan.Precondition)
		}
	}
}

// Round 3 #2/#3: a group whose error came from an unrelated P-step it called
// (and that is sent as failed) is not warned about.
func TestPlanSteps_GroupFailureCarriedByAnUnrelatedPathIsNoWarning(t *testing.T) {
	plan := PlanSteps([]TestStep{
		failed(step("P1 Login", step("P1.1 Open"), failed(step("P2 Seed"), "seed failed")), "seed failed"),
	})
	if len(plan.Warnings) != 0 {
		t.Errorf("warnings: %v", plan.Warnings)
	}
	var got []string
	for _, p := range plan.Precondition {
		got = append(got, p.Path+" "+p.Status)
	}
	if want := []string{"P1.1 passed", "P2 failed"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v want %v", got, want)
	}
}

// Round 3 #7: a merged duplicate carries the failing occurrence's title too.
func TestPlanSteps_MergedDuplicateKeepsTheFailingTitle(t *testing.T) {
	plan := PlanSteps([]TestStep{
		step("P1.2 Refresh (setup)"),
		failed(step("P1.2 Refresh (retry)"), "boom"),
	})
	if plan.Precondition[0].Title != "P1.2 Refresh (retry)" || plan.Precondition[0].Status != "failed" {
		t.Errorf("%+v", plan.Precondition[0])
	}
}
