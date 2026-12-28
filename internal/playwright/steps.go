package playwright

import (
	"fmt"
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
	// Warnings are failures the plan could not give to any step, for the
	// import report. They carry no short code; the caller prefixes it.
	Warnings []string
	// DroppedGroupSteps counts occurrences not sent because their path is a
	// step group in this test: the planner's side of what the server
	// reports as a group path (precondition_steps_unknown).
	DroppedGroupSteps int
	// Occurrences is every P-step met, in order, group wrappers and repeats
	// included: what the title check (OB-1159) compares with the snapshot.
	Occurrences []PreconditionOccurrence
}

// IsUserStep reports whether a step is the user's own `test.step`.
//
// Playwright's JSON reporter writes NO category: it keeps only the steps of
// category "test.step" and serialises each as {title, duration, error, steps}
// (checked against a real report from Playwright 1.60.0, kept as
// testdata/results-real-psteps.json). So on a real results.json every step
// is a user step with an empty Category. A category that IS present
// (hand-written or other producers) is honoured: only "test.step" is a user
// step, and expect / hook / fixture / pw:api are not.
func IsUserStep(s *TestStep) bool {
	return s.Category == "test.step" || s.Category == ""
}

// PlanStepsByNumber is the step mapping of v0.12.2 and of
// --no-precondition-paths: every top-level user step is a main step, numbered
// 1, 2, 3 in order, whatever its title; nested steps are not numbered; no
// step is reported by path.
func PlanStepsByNumber(steps []TestStep) StepPlan {
	var plan StepPlan
	idx := 0
	for i := range steps {
		s := &steps[i]
		if !IsUserStep(s) {
			continue
		}
		idx++
		plan.Main = append(plan.Main, MainStepResult{StepResult: resultOf(s), Index: idx})
	}
	return plan
}

// PlanSteps splits a test result's steps into the case's own steps and the
// shared step occurrences (P-steps).
//
// Main steps: every TOP-LEVEL user step without a path prefix, numbered 1, 2,
// 3 in order; nested steps are not numbered. Without any path-titled step this
// is exactly PlanStepsByNumber. A top-level step titled with a path is a
// P-step and takes NO number, so a setup helper wrapped in `test.step('P1 …')`
// does not shift the numbers of the steps after it.
//
// P-steps are found at any depth of the step tree: inside a P-step (a group's
// helper calling its steps' helpers) and inside a main step (a helper called
// mid-test). Playwright's JSON reporter drops hook steps, so a step run in a
// beforeEach is not in results.json at all; a producer that does keep hook
// nodes gets their P-steps found too.
//
// Groups. A P-step is a group occurrence when it has a P-step below it whose
// path extends its own (P1 above P1.2 or P1.2.1). A group's status is derived
// on the server, so the group is not sent; its descendants are. A P-step whose
// P-descendants all have unrelated paths (P1 calling a P2 helper) is a leaf:
// it is sent, and so are they. A group that failed while none of its reported
// descendants failed (an expect in the helper's own body, or an error between
// its steps) is not pinned on any step, because which step was running is not
// known; it becomes a warning naming the group.
//
// Repeats. A path occurring more than once is sent once, at its first
// position, as failed if any occurrence failed (the first failure's message is
// the comment). A path seen as a group in ANY occurrence is a group for the
// whole test: its leaf occurrences are not sent, whichever order they came in,
// and a failed one becomes a warning.
func PlanSteps(steps []TestStep) StepPlan {
	pl := &planner{seen: map[string]int{}, groups: map[string]bool{}}
	idx := 0
	for i := range steps {
		s := &steps[i]
		if !IsUserStep(s) {
			pl.collect(s.Steps)
			continue
		}
		if path, ok := PreconditionPath(s.Title); ok {
			pl.add(s, path)
			continue
		}
		idx++
		pl.plan.Main = append(pl.plan.Main, MainStepResult{StepResult: resultOf(s), Index: idx})
		pl.collect(s.Steps)
	}
	return pl.finish()
}

type planner struct {
	plan   StepPlan
	seen   map[string]int  // leaf path → index in plan.Precondition
	groups map[string]bool // paths seen as a group occurrence
}

func (pl *planner) collect(steps []TestStep) {
	for i := range steps {
		s := &steps[i]
		if IsUserStep(s) {
			if path, ok := PreconditionPath(s.Title); ok {
				pl.add(s, path)
				continue
			}
		}
		pl.collect(s.Steps)
	}
}

func (pl *planner) add(s *TestStep, path string) {
	hasSteps := hasDescendantPath(s.Steps, path+".")
	pl.plan.Occurrences = append(pl.plan.Occurrences, PreconditionOccurrence{Path: path, Title: s.Title, HasSteps: hasSteps, Failed: s.Error != nil})
	if hasSteps {
		pl.groups[path] = true
		pl.collect(s.Steps)
		// Any failed P-step below counts, a P2 helper called from P1 too:
		// that failure is reported on a step that is sent.
		if s.Error != nil && !hasFailedDescendantPath(s.Steps, "P") {
			pl.plan.Warnings = append(pl.plan.Warnings, fmt.Sprintf(
				"step group %s failed outside its steps, so none of its steps is marked failed: %s",
				path, firstLine(s.Error.Message)))
		}
		return
	}
	r := resultOf(s)
	if at, dup := pl.seen[path]; dup {
		if prev := &pl.plan.Precondition[at]; prev.Status != "failed" && r.Status == "failed" {
			prev.StepResult = r
		}
	} else {
		pl.seen[path] = len(pl.plan.Precondition)
		pl.plan.Precondition = append(pl.plan.Precondition, PreconditionStepResult{StepResult: r, Path: path})
	}
	// Unrelated P-steps inside a leaf (P1 calling a P2 helper) are reported
	// too.
	pl.collect(s.Steps)
}

// hasFailedDescendantPath reports whether a user step below, with a path
// starting with prefix, failed.
func hasFailedDescendantPath(steps []TestStep, prefix string) bool {
	for i := range steps {
		s := &steps[i]
		if IsUserStep(s) && s.Error != nil {
			if p, ok := PreconditionPath(s.Title); ok && strings.HasPrefix(p, prefix) {
				return true
			}
		}
		if hasFailedDescendantPath(s.Steps, prefix) {
			return true
		}
	}
	return false
}

// finish drops the leaf entries of paths that are a group anywhere in the
// test, so the outcome does not depend on which occurrence came first or on
// where a group's steps were nested.
func (pl *planner) finish() StepPlan {
	// A path is also a group when another path reported anywhere in the test
	// extends it (P1 and a separate P1.2): the server decides by the path
	// set, not by where the helper happened to nest its steps.
	for _, p := range pl.plan.Precondition {
		for _, q := range pl.plan.Precondition {
			if strings.HasPrefix(q.Path, p.Path+".") {
				pl.groups[p.Path] = true
				break
			}
		}
	}
	for g := range pl.groups {
		for parent := g; strings.Contains(parent, "."); {
			parent = parent[:strings.LastIndex(parent, ".")]
			pl.groups[parent] = true
		}
	}
	if len(pl.groups) == 0 {
		return pl.plan
	}
	kept := pl.plan.Precondition[:0]
	for _, p := range pl.plan.Precondition {
		if !pl.groups[p.Path] {
			kept = append(kept, p)
			continue
		}
		pl.plan.DroppedGroupSteps++
		if p.Status == "failed" {
			// The title goes in raw, not %q: the import redacts the warning,
			// and a --redact pattern is written for the text as it was.
			pl.plan.Warnings = append(pl.plan.Warnings, fmt.Sprintf(
				"%s is a step group in this test (steps under it are reported), so its failed step '%s' is not sent: %s",
				p.Path, StripANSI(p.Title), firstLine(p.Comment)))
		}
	}
	pl.plan.Precondition = kept
	return pl.plan
}

// hasDescendantPath reports whether a user step below has a path starting
// with prefix ("P1." for P1).
func hasDescendantPath(steps []TestStep, prefix string) bool {
	for i := range steps {
		s := &steps[i]
		if IsUserStep(s) {
			if p, ok := PreconditionPath(s.Title); ok && strings.HasPrefix(p, prefix) {
				return true
			}
		}
		if hasDescendantPath(s.Steps, prefix) {
			return true
		}
	}
	return false
}

// ansiRE matches the terminal colour codes Playwright writes into error
// messages (ESC [ … m). Nothing the import sends is shown in a terminal: the
// dashboard renders step comments and failure.json verbatim, so a code there
// is escape garbage.
var ansiRE = regexp.MustCompile("\x1b\\[[0-9;]*m")

// StripANSI removes terminal colour codes from text the import sends. Call it
// BEFORE the redactor: a code inside a secret ("tok\x1b[2men=…") would
// otherwise hide it from the redactor's pattern.
func StripANSI(s string) string {
	return ansiRE.ReplaceAllString(s, "")
}

// FirstLine is the first line of an error message, without terminal colour
// codes: the form a warning quotes it in.
func FirstLine(s string) string { return firstLine(s) }

func firstLine(s string) string {
	s = StripANSI(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

func resultOf(s *TestStep) StepResult {
	r := StepResult{Title: s.Title, Status: "passed"}
	if s.Error != nil {
		r.Status = "failed"
		r.Comment = s.Error.Message
	}
	return r
}
