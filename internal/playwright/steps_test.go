package playwright

import (
	"reflect"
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
