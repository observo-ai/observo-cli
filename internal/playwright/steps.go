package playwright

import (
	"regexp"
	"strings"
)

// OB-1150: a test.step whose title starts with a precondition path reports a
// shared step occurrence of the run case (a "P-step"), not a step of the case.
// Step groups are generated into helpers that wrap themselves in
// `test.step('P1 Login', …)`, and their steps in `test.step('P1.2 Refresh
// token', …)`; the import sends those to the run case's Preconditions snapshot
// by path, while the case's own steps keep going by number.
//
// What counts as a path prefix, and why it is this strict:
//
//   - an upper-case P, then one or more 1-based positions joined by dots:
//     P1, P1.2, P10.3.1. No zero, no leading zero (P0, P01, P1.0 are not
//     paths), which is also what the server accepts;
//   - then the end of the title, whitespace, or a colon. A single dot may sit
//     between the path and the whitespace / end ("P1.2. Refresh token").
//
// So "Prepare data", "P2P transfer", "P1-2 transfer", "P 1 login", "p1 login"
// and "Step P1.2" are ordinary step titles. Lower case is NOT a path on
// purpose: the server would accept "p1.2", but a title is prose, and the
// generator always writes an upper-case P.
var preconditionTitleRE = regexp.MustCompile(`^P([1-9][0-9]*(?:\.[1-9][0-9]*)*)(?:\.?(?:\s|$)|:)`)

// PreconditionPath returns the path a step title addresses ("P1.2") and true,
// or "" and false when the title is an ordinary step title. Leading whitespace
// is ignored.
func PreconditionPath(title string) (string, bool) {
	m := preconditionTitleRE.FindStringSubmatch(strings.TrimLeft(title, " \t"))
	if m == nil {
		return "", false
	}
	return "P" + m[1], true
}

// StepResult is the outcome the import reports for one step: passed, or
// failed with the step's error message as the comment.
type StepResult struct {
	Title   string
	Status  string // passed | failed
	Comment string
}

// MainStepResult is a step of the case, addressed by its 1-based number.
type MainStepResult struct {
	StepResult
	Index int
}

// PreconditionStepResult is a shared step occurrence, addressed by its path.
type PreconditionStepResult struct {
	StepResult
	Path string
}

// StepPlan is what one test result's step tree reports.
type StepPlan struct {
	Main         []MainStepResult
	Precondition []PreconditionStepResult
}

// PlanSteps splits a test result's steps into the case's own steps and the
// shared step occurrences.
//
// Main steps are unchanged from before OB-1150 for any step without a path
// prefix: every TOP-LEVEL step of category "test.step" is a main step, numbered
// 1, 2, 3 in order, and nested test.steps are not main steps. The one change is
// that a top-level step titled with a path is a P-step and does NOT take a
// number, so a setup helper wrapped in `test.step('P1 …')` does not shift the
// numbers of the steps after it.
//
// P-steps are found at any depth: inside a P-step (a group's helper calling
// its steps' helpers), inside a main step (a helper called mid-test) and
// inside non-test.step nodes such as hooks. A P-step that has P-steps below it
// is a container (a group: its status is derived on the server and cannot be
// set), so only its P-descendants are reported; a P-step with none is reported
// itself. When the same path occurs more than once, it is reported once, at
// its first position, as failed if any occurrence failed (the first failure's
// message is the comment).
func PlanSteps(steps []TestStep) StepPlan {
	var plan StepPlan
	seen := map[string]int{} // path → index in plan.Precondition
	idx := 0
	for i := range steps {
		s := &steps[i]
		if s.Category != "test.step" {
			collectPreconditionSteps(s.Steps, &plan, seen)
			continue
		}
		if path, ok := PreconditionPath(s.Title); ok {
			addPreconditionStep(s, path, &plan, seen)
			continue
		}
		idx++
		plan.Main = append(plan.Main, MainStepResult{StepResult: resultOf(s), Index: idx})
		collectPreconditionSteps(s.Steps, &plan, seen)
	}
	return plan
}

func collectPreconditionSteps(steps []TestStep, plan *StepPlan, seen map[string]int) {
	for i := range steps {
		s := &steps[i]
		if s.Category == "test.step" {
			if path, ok := PreconditionPath(s.Title); ok {
				addPreconditionStep(s, path, plan, seen)
				continue
			}
		}
		collectPreconditionSteps(s.Steps, plan, seen)
	}
}

func addPreconditionStep(s *TestStep, path string, plan *StepPlan, seen map[string]int) {
	if hasPreconditionStep(s.Steps) {
		collectPreconditionSteps(s.Steps, plan, seen)
		return
	}
	r := resultOf(s)
	if at, dup := seen[path]; dup {
		if prev := &plan.Precondition[at]; prev.Status != "failed" && r.Status == "failed" {
			prev.Status, prev.Comment = r.Status, r.Comment
		}
		return
	}
	seen[path] = len(plan.Precondition)
	plan.Precondition = append(plan.Precondition, PreconditionStepResult{StepResult: r, Path: path})
}

func hasPreconditionStep(steps []TestStep) bool {
	for i := range steps {
		if steps[i].Category == "test.step" {
			if _, ok := PreconditionPath(steps[i].Title); ok {
				return true
			}
		}
		if hasPreconditionStep(steps[i].Steps) {
			return true
		}
	}
	return false
}

func resultOf(s *TestStep) StepResult {
	r := StepResult{Title: s.Title, Status: "passed"}
	if s.Error != nil {
		r.Status = "failed"
		r.Comment = s.Error.Message
	}
	return r
}
