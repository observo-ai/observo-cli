package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/observo-ai/observo-cli/internal/api"
	"github.com/observo-ai/observo-cli/internal/config"
	"github.com/observo-ai/observo-cli/internal/knownbugs"
	"github.com/observo-ai/observo-cli/internal/output"
	"github.com/observo-ai/observo-cli/internal/playwright"
	"github.com/observo-ai/observo-cli/internal/state"

	"github.com/spf13/cobra"
)

// Flags for `observo run import …`. Kept as package-level vars to
// match the existing cmd/* convention (run_create.go, run_attach.go).
var (
	riFrom        string
	riProject     string
	riRunID       string
	riResultsJSON string
	riSourceRoot  string
	riRedact      string
	riUploadPass  bool
	riDryRun      bool
	riExtractOnly bool
	riStateFile   string
	riNoPPaths    bool
	riNoPTitles   bool
)

var runImportCmd = &cobra.Command{
	Use:   "import [results-dir]",
	Short: "Bulk-import a Playwright test-results directory into an Observo run",
	Long: `Parse a Playwright test-results directory + its JSON reporter output
(results.json) and upload every artifact to an Observo run: video.webm,
trace.zip, screenshot.png as-is, plus extracted console.json,
network.json, and failure.json per failed test.

Short-code resolution priority (first match wins):
  1. Test tag '@observo:OB-N'  (recommended — explicit, never wrong)
  2. 'OB-N' token in test or describe titles
  3. 'OB-N' token in attachment directory names (legacy bash-script
     compatibility)

Cases without a resolvable short code are skipped with a warning;
the import does not fail.

Steps: each top-level test.step is the case's step 1, 2, 3 … in order.
A test.step titled with a precondition path — 'P1', 'P1.2', 'P10.3.1',
then a space, a colon or the end of the title — reports the shared step
at that path in the run case's Preconditions instead, and takes no step
number. P-steps are found at any depth (a group helper's steps inside
its 'P1 …' step); a P-step with P-steps under its own path inside it
is a group and only its steps are reported. A path the run case does
not have is a warning, not a failure. --no-precondition-paths turns
this off and numbers every top-level step, as v0.12.2 did: use it if
your step titles start with P<number> for another reason.

A path is a position, and the step at it changes when the group is edited.
So before it sends them, the import reads the run case's precondition steps
and compares each P-step title (without its 'P1.2 ', 'P1.2. ' or 'P1.2:'
prefix) with the step's action, or a group's name. Both sides are
normalised the way the QA toolkit writes them: whitespace collapsed,
trimmed, cut to 120 characters. If any P-step of a top-level group (P1 and
everything under it) does not match, none of that group's statuses is sent,
and a warning names the path and both texts
(precondition_steps_title_skipped). --no-precondition-title-check sends by
path alone: use it if your P-step titles differ from the step texts on
purpose.

Known bugs: an annotation { type: 'issue', description: 'PD-742' } (a Jira
key or issue URL) on a failed, skipped or timed-out test is attached to its
run case as the known cause. Shown only — the status is what the test
reported; passed tests get none; a re-import attaches nothing twice. Not with
--extract-only, which writes no status.

Coexistence: this is a POST-MORTEM importer — for live test-by-test
status updates during the run use the @observo/playwright-reporter npm
package or the existing reporter shim. Running both against the same
run is safe (last writer wins) but redundant.

When --project / --run are unset, they're read from the state file
written by 'run create'.

Examples:
  # CI-style: pre-create run, then bulk-import after npx playwright test
  observo run create --plan REGR --project OB
  npx playwright test
  observo run import ./test-results --run RUN-42

  # Inspect the plan without uploading
  observo run import ./test-results --run RUN-42 --dry-run

  # Extend redaction beyond the built-in Authorization/token defaults
  observo run import ./test-results --run RUN-42 --redact '(?i)session_id'`,
	Args: cobra.MaximumNArgs(1),
	RunE: runImportExec,
}

func init() {
	runCmd.AddCommand(runImportCmd)
	f := runImportCmd.Flags()
	f.StringVar(&riFrom, "from", "playwright", "source format (only 'playwright' supported in v0.7)")
	f.StringVar(&riProject, "project", "", "project UUID or short code (default: from state file)")
	f.StringVar(&riRunID, "run", "", "run UUID or short key (e.g. RUN-42); default: from state file")
	f.StringVar(&riResultsJSON, "results-json", "", "path to Playwright JSON reporter output (default: <results-dir>/results.json)")
	f.StringVar(&riSourceRoot, "source-root", "", "directory to resolve source_excerpt paths against (default: current working directory)")
	f.StringVar(&riRedact, "redact", "", "extra regex applied to network/failure bodies (combined with the built-in default)")
	f.BoolVar(&riUploadPass, "upload-passed", false, "also upload attachments for passing cases (default: failed/blocked only)")
	f.BoolVar(&riDryRun, "dry-run", false, "parse and print the plan; do not call the API")
	f.BoolVar(&riExtractOnly, "extract-only", false, "skip case/step PATCHes and raw artifact uploads; only extract trace + errors into console.json / network.json / failure.json and upload those (for runs that already have a live writeback reporter handling status)")
	f.StringVar(&riStateFile, "state-file", state.DefaultPath, "where to read project/run from when flags are unset")
	f.BoolVar(&riNoPPaths, "no-precondition-paths", false, "do not read 'P1.2 …' step titles as shared-step paths: number every top-level step as v0.12.2 did, and send nothing by path (use this if your step titles start with P<number> for another reason)")
	f.BoolVar(&riNoPTitles, "no-precondition-title-check", false, "send P-step statuses by path alone, without first checking each title against the run case's precondition steps (use this if your P-step titles differ from the step texts on purpose)")
}

// importSummary is the JSON shape `--json` mode emits — picked up by CI
// scripts (and the dogfood replacement of upload-playwright-attachments.sh)
// for assertion-style verification.
type importSummary struct {
	Run            string `json:"run"`
	Project        string `json:"project,omitempty"`
	ResultsJSON    string `json:"results_json"`
	TotalSpecs     int    `json:"total_specs"`
	ResolvedCases  int    `json:"resolved_cases"`
	SkippedNoCode  int    `json:"skipped_no_code"`
	AttachmentsOK  int    `json:"attachments_ok"`
	AttachmentsErr int    `json:"attachments_err"`
	StepsPatched   int    `json:"steps_patched"`
	BugsAttached   int    `json:"bugs_attached"`
	BugsAlready    int    `json:"bugs_already_linked"`
	BugsErr        int    `json:"bugs_err"`
	DryRun         bool   `json:"dry_run,omitempty"`

	// OB-1150: shared step occurrences (P-steps) reported by path. Kept out
	// of steps_patched, which still counts the case's own steps only.
	PreconditionStepsPatched int `json:"precondition_steps_patched"`
	// P-steps whose path the run case does not have (or that name a group):
	// warned about and skipped, never a failed import.
	PreconditionStepsUnknown int `json:"precondition_steps_unknown"`
	// P-steps not sent because the server predates P-steps.
	PreconditionStepsUnsupported int `json:"precondition_steps_unsupported"`
	// OB-1159: P-steps not sent by the title check: a P-step of their
	// top-level group does not match the run case's snapshot, or the
	// snapshot could not be read to check it. Counted in --dry-run too, where
	// it stays 0 because the snapshot is not read.
	PreconditionStepsTitleSkipped int `json:"precondition_steps_title_skipped"`
	// Warnings is everything the import skipped and the user should look at.
	Warnings []string `json:"warnings"`
}

func runImportExec(cmd *cobra.Command, args []string) error {
	if !strings.EqualFold(riFrom, "playwright") {
		return fmt.Errorf("--from %q not supported (only 'playwright' in v0.7)", riFrom)
	}

	resultsDir := "."
	if len(args) == 1 {
		resultsDir = args[0]
	}

	resultsJSON := riResultsJSON
	if resultsJSON == "" {
		resultsJSON = filepath.Join(resultsDir, "results.json")
	}

	cfg := config.Resolve(flagAPIKey, flagBaseURL, flagJSON, flagVerbose)
	// In --dry-run we still want to surface config-shape mistakes (bad
	// base URL, malformed API key), but missing API key is fine — no
	// API calls happen. Skip the API-key portion of Validate for dry-run.
	if !riDryRun {
		if err := cfg.Validate(); err != nil {
			return err
		}
	}

	redact, err := playwright.NewRedactor(riRedact)
	if err != nil {
		return err
	}

	// Project / run resolution. Dry-run is lenient: missing values just
	// echo "" in the summary; useful when a developer wants to verify
	// the parser handles a test-results dir before wiring auth.
	projectID, runID := riProject, riRunID
	if !riDryRun && (projectID == "" || runID == "") {
		pid, rid, sErr := resolveProjectAndRun(projectID, runID, riStateFile)
		if sErr != nil {
			// Split the two failure modes:
			//   1. State file genuinely missing → user simply hasn't
			//      run `observo run create` yet. Clean help message;
			//      explicitly avoid the shared helper's "--run-id"
			//      text (this subcommand declares --run, not --run-id).
			//   2. State file exists but is corrupt / unparseable →
			//      the real fix is to repair or delete it, NOT to
			//      run `observo run create` again. Surface the
			//      underlying error so the user knows why state
			//      loading failed.
			if errors.Is(sErr, state.ErrNotFound) {
				return fmt.Errorf("missing --project or --run (and no state file from a prior `observo run create`)")
			}
			return fmt.Errorf("loading state file %s: %w", riStateFile, sErr)
		}
		projectID, runID = pid, rid
	}

	// Parse Playwright JSON reporter output.
	fh, err := os.Open(resultsJSON)
	if err != nil {
		return fmt.Errorf("open results.json (%s): %w", resultsJSON, err)
	}
	defer fh.Close()
	results, err := playwright.ParseResults(fh)
	if err != nil {
		return err
	}

	sourceRoot := riSourceRoot
	if sourceRoot == "" {
		// Default to the rootDir Playwright recorded in its config.
		sourceRoot = results.Config.RootDir
	}
	if sourceRoot == "" {
		// Last-resort default: current working directory. This makes
		// failure.go's path-traversal guard always active — without a
		// non-empty root the guard short-circuits and a hostile
		// results.json with `location.file: "/etc/shadow"` would leak
		// up to 7 lines of that file into the uploaded failure.json.
		// Real risk on CI that processes external-PR test artifacts.
		// Errors here are tolerated: a Getwd failure leaves the guard
		// disabled, which is what the previous behaviour already was.
		if cwd, err := os.Getwd(); err == nil {
			sourceRoot = cwd
		}
	}

	// Build the API client only when not dry-running. Keeps dry-run
	// fully offline so it can run on a dev laptop without
	// OBSERVO_API_KEY in the env.
	var client *api.Client
	if !riDryRun {
		c, err := api.New(api.Options{
			BaseURL:   cfg.BaseURL,
			APIKey:    cfg.APIKey,
			UserAgent: userAgent(),
			Verbose:   cfg.Verbose,
		})
		if err != nil {
			return err
		}
		client = c
	}

	summary := importSummary{
		Run:         runID,
		Project:     projectID,
		ResultsJSON: resultsJSON,
		DryRun:      riDryRun,
	}

	stderr := cmd.ErrOrStderr()
	ctx := context.Background()
	var pSteps preconditionStepState
	var runUUID runUUIDState
	var bugTally knownBugTally
	var pendingBugs pendingBugs
	extractOnlyBugs := false
	results.IterTests(func(parents []string, spec *playwright.Spec) {
		summary.TotalSpecs++
		final := pickFinalResult(spec)
		titles := append(append([]string(nil), parents...), spec.Title)

		var attachmentPaths []string
		if final != nil {
			for _, a := range final.Attachments {
				if a.Path != "" {
					attachmentPaths = append(attachmentPaths, a.Path)
				}
			}
		}
		// titles is searched in order by ResolveShortCode (first match
		// wins). Build the resolver input innermost-first so the most
		// specific scope is tried before its ancestors:
		//
		//   spec.Title → innermost describe → … → outermost describe
		//
		// Playwright passes `parents` outermost-to-innermost via
		// walkSuite, so we reverse them before prepending spec.Title.
		// Two failure modes this prevents:
		//   1. `describe("OB-3 Auth", () => test("OB-7 login", ...))`
		//      — without spec.Title-first, OB-3 captures the test
		//      intended for OB-7.
		//   2. `describe("OB-3", () => describe("OB-5", () =>
		//      test("no-code")))` — without parents reversed, OB-3
		//      (outer) wins over OB-5 (inner, more specific).
		parentChain := titles[:len(titles)-1]
		titlesInnerFirst := make([]string, 0, len(titles))
		titlesInnerFirst = append(titlesInnerFirst, spec.Title)
		for i := len(parentChain) - 1; i >= 0; i-- {
			titlesInnerFirst = append(titlesInnerFirst, parentChain[i])
		}
		code := playwright.ResolveShortCode(spec.Tags, titlesInnerFirst, attachmentPaths)
		if code == "" {
			summary.SkippedNoCode++
			fmt.Fprintf(stderr, "skip: no OB-N short code resolved for %q\n",
				strings.Join(titles, " » "))
			return
		}

		if final == nil {
			// Spec resolved a code but Playwright wrote zero results
			// (e.g. test.skip() at the suite level). No work to do
			// here — and ResolvedCases must NOT increment, since it
			// would inflate the count above steps_patched /
			// attachments_ok and break CI assertions like
			// "resolved == steps + attachments".
			fmt.Fprintf(stderr, "%s: spec has no results (skipped test) — leaving case status untouched\n", code)
			return
		}
		summary.ResolvedCases++
		status := playwright.MapStatus(final.Status)
		// The run UUID the case PATCH answered (OB-1159): the snapshot read
		// takes a run UUID only, while every write here takes --run as given.
		caseRunID := ""

		// PATCH case status first so subsequent attachment uploads can
		// scope to a run-case row that the server now knows about.
		// --extract-only skips this: an upstream live reporter
		// (e.g. e2e/reporters/observo-reporter.ts) is presumed to be
		// PATCHing status + steps already; this command then runs only
		// to extract + upload console.json / network.json /
		// failure.json that the reporter doesn't produce.
		switch {
		case riExtractOnly:
			// no log — extract-only intentionally hides what it skips
		case riDryRun:
			fmt.Fprintf(stderr, "would PATCH %s status=%s\n", code, status)
		default:
			rc, err := client.EnsureAndUpdateRunCaseRef(ctx, runID, code, status, "")
			if err != nil {
				fmt.Fprintf(stderr, "%s: PATCH case status: %v\n", code, err)
				// Continue to attachments anyway — server may have the
				// case already attached and reject is on something else.
				// No status was written, so no known bug is recorded.
			} else {
				caseRunID = rc.RunID
				// Known bugs (OB-1163): attached after the walk, on the
				// status the run case ends at (two specs can share a code).
				pendingBugs.record(code, rc.ID, status, knownbugs.FromAnnotations(specAnnotations(spec, final)))
			}
		}
		switch {
		case riExtractOnly:
			// First, as in the switch above, so a dry run of it previews no
			// attach. No PATCH ran, so there is no run case to attach to:
			// the live reporter that owns status owns known bugs too.
			if bugs := knownbugs.FromAnnotations(specAnnotations(spec, final)); len(bugs) > 0 && knownbugs.Explains(status) {
				extractOnlyBugs = true
			}
		case riDryRun:
			pendingBugs.record(code, "", status, knownbugs.FromAnnotations(specAnnotations(spec, final)))
		}

		// Steps. Every top-level user step is step 1, 2, 3 … (1-based);
		// a user step is category "test.step" or, as Playwright's JSON
		// reporter writes it, no category at all (playwright.IsUserStep).
		// OB-1150 takes out of that numbering the steps titled with a
		// precondition path (P1.2 …): those report the run case's shared
		// step occurrences by path. --no-precondition-paths keeps every
		// top-level step numbered, as v0.12.2 did. --extract-only skips
		// all step PATCHes for the same reason as the case PATCH.
		var plan playwright.StepPlan
		if riNoPPaths {
			plan = playwright.PlanStepsByNumber(final.Steps)
		} else {
			plan = playwright.PlanSteps(final.Steps)
		}
		// The case verdict is the importer's, from the test's final status,
		// and it must be the last word. On the server a failed step sets the
		// case to failed (any verdict), and a failed shared step takes a
		// passed case back to in_progress. A test can pass with a failed
		// step (an error caught in user code: test.step(…).catch(…)) or end
		// blocked with one (a timeout hit inside the step). The steps are
		// sent as they were, so the step record stays true, and the case
		// verdict is written again after them when a step write may have
		// moved it:
		//   - a failed step (main or shared) under a verdict that is not
		//     failed;
		//   - main steps that were all passed under a verdict that is not
		//     passed: a server older than OB-1143 promotes the case to
		//     passed, unconditionally, once every step is passed (a test
		//     that failed in an expect after its last step).
		// A step counts once its PATCH was sent, whatever the client saw:
		// a timeout or a 5xx can come after the server committed. A failed
		// test with a failed step needs neither, so its requests are the
		// v0.12.2 ones.
		//
		// A skipped test sends no step status: Playwright writes a step
		// with no error for a step that ran before test.skip() and for a
		// test.step.skip(), and either would import as passed.
		var mainSent, mainFailedSent, failedSent bool
		if !riExtractOnly && status != "skipped" {
			for _, step := range plan.Main {
				if !riDryRun {
					mainSent = true
					if step.Status == "failed" {
						mainFailedSent, failedSent = true, true
					}
					if err := client.UpdateRunCaseStep(ctx, api.UpdateRunCaseStepRequest{
						RunID:     runID,
						ShortCode: code,
						StepIndex: step.Index,
						Status:    step.Status,
						Comment:   redact.Apply(playwright.StripANSI(step.Comment)),
					}); err != nil {
						fmt.Fprintf(stderr, "%s step %d: PATCH: %v\n", code, step.Index, err)
						continue
					}
					// Counter reflects actual successful API calls only; in
					// dry-run no PATCH was made, so `steps_patched` stays
					// 0 — important for CI scripts that gate on summary
					// JSON before promoting a real import. (Same pattern
					// applies to AttachmentsOK below.)
					summary.StepsPatched++
				} else {
					fmt.Fprintf(stderr, "would PATCH %s step %d status=%s\n", code, step.Index, step.Status)
				}
			}
			precondition := plan.Precondition
			if len(precondition) > 0 && !riNoPTitles {
				precondition = checkPreconditionTitles(ctx, client, stderr, func() runRef {
					return runUUID.forCase(ctx, client, stderr, &summary, redact, projectID, runID, caseRunID)
				}, code, plan, redact, &summary, &pSteps)
			}
			for _, step := range precondition {
				if importPreconditionStep(ctx, client, stderr, runID, code, step, redact, &summary, &pSteps) &&
					step.Status == "failed" {
					failedSent = true
				}
			}
			for _, w := range plan.Warnings {
				warnf(stderr, &summary, redact, code, "%s", w)
			}
			summary.PreconditionStepsUnknown += plan.DroppedGroupSteps
		}
		reassert := (failedSent && status != "failed") ||
			(mainSent && !mainFailedSent && status != "passed")
		if reassert {
			// The same status as the first PATCH, so the known bug recorded
			// there (OB-1163) is already on the verdict the case ends at.
			// Recorded again here so a case whose first PATCH failed but whose
			// verdict this write did land still gets its known bug.
			rc, err := client.EnsureAndUpdateRunCaseRef(ctx, runID, code, status, "")
			if err != nil {
				fmt.Fprintf(stderr, "%s: PATCH case status after its steps: %v\n", code, err)
			} else {
				pendingBugs.record(code, rc.ID, status, knownbugs.FromAnnotations(specAnnotations(spec, final)))
			}
		}

		// Attachments: skip passing AND skipped cases unless
		// --upload-passed. The gate exists to keep storage bounded on
		// a green run — passing tests rarely produce useful debug
		// payloads, and skipped tests with `test.info().attach()`
		// before the skip() call would otherwise upload silently
		// despite the test never running. failed / blocked still
		// upload unconditionally — that's the debug signal users
		// actually need.
		if (status == "passed" || status == "skipped") && !riUploadPass {
			return
		}

		// 1. Direct artifact files (.webm / .zip / .png / etc.).
		// --extract-only skips raw uploads — the live reporter that
		// owns case/step PATCHes is presumed to push these already,
		// so re-uploading via the CLI would duplicate attachment rows
		// in the dashboard.
		if !riExtractOnly {
			for _, att := range final.Attachments {
				if att.Path == "" {
					// Playwright can emit small attachments (custom
					// test.info().attach() with a buffer payload) as
					// inline base64 in `body` with no `path`. v1 doesn't
					// decode+upload these — warn so the user knows a named
					// attachment was skipped rather than silently lost.
					if att.Body != "" {
						fmt.Fprintf(stderr,
							"%s: skipping inline attachment %q (no file path; v1 only uploads path-backed attachments)\n",
							code, att.Name)
					}
					continue
				}
				if !riDryRun {
					if _, err := client.UploadAttachment(ctx, api.UploadAttachmentRequest{
						ProjectID: projectID,
						RunID:     runID,
						RunCaseID: code,
						FilePath:  att.Path,
					}); err != nil {
						fmt.Fprintf(stderr, "%s: upload %s: %v\n", code, att.Name, err)
						summary.AttachmentsErr++
						continue
					}
					summary.AttachmentsOK++
				} else {
					fmt.Fprintf(stderr, "would upload %s for %s\n", att.Path, code)
				}
			}
		} // end !riExtractOnly raw-upload block

		// 2. Extracted console.json + network.json from trace.zip (if any).
		//    Guard with len(...) > 0 so a trace without console events
		//    or without network requests doesn't upload an empty `[]`
		//    array — saves a round-trip, keeps AttachmentsOK honest, and
		//    avoids creating an attachment row the FE viewer would have
		//    to special-case as "no data" instead of "no attachment".
		if tracePath := pickTraceZip(final.Attachments); tracePath != "" {
			tr, err := playwright.ExtractTrace(tracePath, redact)
			if err != nil {
				// Soft failure — partial console/network may still be in tr.
				fmt.Fprintf(stderr, "%s: extract %s: %v (uploading whatever extracted)\n",
					code, tracePath, err)
			}
			if len(tr.Console) > 0 {
				if err := uploadExtractedJSON(ctx, client, stderr, projectID, runID, code,
					"console.json", tr.Console, riDryRun, &summary); err != nil {
					summary.AttachmentsErr++
				}
			}
			if len(tr.Network) > 0 {
				if err := uploadExtractedJSON(ctx, client, stderr, projectID, runID, code,
					"network.json", tr.Network, riDryRun, &summary); err != nil {
					summary.AttachmentsErr++
				}
			}
		}

		// 3. failure.json from errors[].
		if len(final.Errors) > 0 {
			failures := make([]playwright.Failure, 0, len(final.Errors))
			for _, e := range final.Errors {
				f := playwright.ExtractFailure(e, sourceRoot)
				// Both Message and Stack must run through redact —
				// HTTP-client libraries (axios / got / node-fetch) embed
				// the full request, including `Authorization: Bearer …`
				// headers, in the thrown error's stack frame. Redacting
				// only Message leaves secrets verbatim in failure.json.
				f.Message = redact.Apply(f.Message)
				f.Stack = redact.Apply(f.Stack)
				failures = append(failures, f)
			}
			if err := uploadExtractedJSON(ctx, client, stderr, projectID, runID, code,
				"failure.json", failures, riDryRun, &summary); err != nil {
				summary.AttachmentsErr++
			}
		}
	})
	pendingBugs.flush(ctx, client, stderr, projectID, riDryRun, &bugTally)
	if extractOnlyBugs {
		fmt.Fprintln(stderr, "note: --extract-only attaches no known bugs (no status is written, so there is no run case to attach them to)")
	}
	summary.BugsAttached, summary.BugsAlready, summary.BugsErr = bugTally.Attached, bugTally.AlreadyLinked, bugTally.Errors

	if summary.PreconditionStepsUnsupported > 0 {
		warnf(stderr, &summary, redact, "",
			"the server does not accept precondition paths (P1.2): %d P-step result(s) were not imported; the case's own steps were. Upgrade the Observo server to record them",
			summary.PreconditionStepsUnsupported)
	}

	p := output.New(cfg.JSON)
	p.Out = cmd.OutOrStdout()
	return p.Result(summaryToMap(summary), summaryHuman(summary))
}

// pickFinalResult selects which test attempt (and therefore which set
// of attachments + steps + errors) to upload for a spec.
//
// Single-project configs — the common case — have spec.Tests with one
// entry, and this just returns its FinalResult().
//
// Multi-project configs (chromium + webkit + firefox …) project the
// same spec across every project. spec.OK is the AND across them, so a
// chromium failure paired with a passing webkit must NOT report
// "passed" just because webkit was iterated last. We pick the result
// with the worst status across all projects so the dashboard surfaces
// the failure that needs attention and uploads the failing browser's
// artifacts. Tie-break: later project wins (preserves the old "last
// projection" behaviour when statuses match).
func pickFinalResult(spec *playwright.Spec) *playwright.TestResult {
	if len(spec.Tests) == 0 {
		return nil
	}
	var worst *playwright.TestResult
	worstRank := -1
	for i := range spec.Tests {
		r := spec.Tests[i].FinalResult()
		if r == nil {
			continue
		}
		if rank := statusSeverity(r.Status); rank >= worstRank {
			worstRank = rank
			worst = r
		}
	}
	return worst
}

// statusSeverity maps a Playwright TestResult.status to a rank — higher
// means "deserves more operator attention". Used by pickFinalResult to
// promote a failing browser over a passing one in multi-project specs.
func statusSeverity(s string) int {
	switch s {
	case "failed":
		return 4
	case "timedOut", "interrupted":
		return 3
	case "skipped":
		return 1
	case "passed":
		return 0
	}
	// Unknown statuses sit above passed but below the explicit failure
	// classes — defensively flag the test for review without overruling
	// a real failure.
	return 2
}

// pickTraceZip finds the Playwright trace.zip among a test's attachments.
// Two-pass selection: a named "trace" attachment with a .zip suffix
// always wins over any other .zip in the list. Both conditions matter:
//
//   - name=="trace" alone is not enough — users do
//     `test.info().attach('trace', { path: 'log.txt' })` for custom
//     debug payloads, and accepting a non-zip path would have
//     zip.OpenReader fail and the real trace.zip would be silently
//     lost as the .zip fallback is then never reached.
//   - .zip extension alone is not enough — a test that attaches a
//     `data.zip` archive would shadow the real Playwright trace if
//     ordered later in the slice.
//
// Within each pass we take the LAST match — matches Playwright's "show
// me the final attempt" convention when retries produce multiple traces.
func pickTraceZip(atts []playwright.PWAttachment) string {
	var named, anyZip string
	for _, a := range atts {
		if a.Path == "" {
			continue
		}
		isZipPath := strings.HasSuffix(strings.ToLower(a.Path), ".zip")
		if strings.EqualFold(a.Name, "trace") && isZipPath {
			named = a.Path
			continue
		}
		if isZipPath {
			anyZip = a.Path
		}
	}
	if named != "" {
		return named
	}
	return anyZip
}

// uploadExtractedJSON writes `payload` to a tempfile, then uploads it
// via the existing UploadAttachment path. We marshal-then-upload
// (instead of holding bytes in memory + base64-encoding ourselves) so
// the upload reuses all the retry / verbose / context-cancellation
// plumbing in internal/api/client.go without a parallel code path.
func uploadExtractedJSON(
	ctx context.Context,
	client *api.Client,
	stderr io.Writer,
	projectID, runID, code, fileName string,
	payload any,
	dryRun bool,
	summary *importSummary,
) error {
	var data []byte
	var err error
	switch v := payload.(type) {
	case []playwright.ConsoleEntry:
		data, err = playwright.MarshalConsole(v)
	case []playwright.NetworkEntry:
		data, err = playwright.MarshalNetwork(v)
	default:
		data, err = json.MarshalIndent(payload, "", "  ")
	}
	if err != nil {
		return fmt.Errorf("marshal %s: %w", fileName, err)
	}

	if dryRun {
		// Counter only reflects actual successful API calls — see
		// the step-PATCH loop above for rationale. Dry-run summary
		// will have AttachmentsOK=0 even when "would upload" lines
		// were printed.
		fmt.Fprintf(stderr, "would upload extracted %s for %s (%d bytes)\n", fileName, code, len(data))
		return nil
	}

	// Server keys attachments off the filename suffix for content-type
	// inference and the dashboard download UX, so the file we point
	// UploadAttachment at must have the meaningful basename (e.g.
	// "console.json", not "observo-console.json3829473").
	//
	// We get there via a per-invocation temp DIRECTORY rather than a
	// per-invocation temp FILE renamed to a fixed name at os.TempDir()
	// root — the rename-to-fixed-name approach races when two `run
	// import` processes (e.g. parallel sharded CI runners on one
	// machine) hit the same /tmp/console.json target. The second
	// Rename atomically overwrites the first process's file, and the
	// first process then uploads the second process's data.
	tmpDir, err := os.MkdirTemp("", "observo-import-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)

	path := filepath.Join(tmpDir, fileName)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return err
	}

	_, uperr := client.UploadAttachment(ctx, api.UploadAttachmentRequest{
		ProjectID: projectID,
		RunID:     runID,
		RunCaseID: code,
		FilePath:  path,
	})
	if uperr != nil {
		fmt.Fprintf(stderr, "%s: upload %s: %v\n", code, fileName, uperr)
		return uperr
	}
	summary.AttachmentsOK++
	return nil
}

// specAnnotations is the annotations of the result whose status was written:
// its test's (the browser project that produced it) and that attempt's own. A
// bug annotated only on chromium is not webkit's known cause.
func specAnnotations(spec *playwright.Spec, final *playwright.TestResult) []knownbugs.Annotation {
	var out []knownbugs.Annotation
	add := func(as []playwright.Annotation) {
		for _, a := range as {
			out = append(out, knownbugs.Annotation{Type: a.Type, Description: a.Description})
		}
	}
	if final == nil {
		return nil
	}
	for i := range spec.Tests {
		for j := range spec.Tests[i].Results {
			if &spec.Tests[i].Results[j] == final {
				add(spec.Tests[i].Annotations)
			}
		}
	}
	add(final.Annotations)
	return out
}

func summaryToMap(s importSummary) map[string]any {
	m := map[string]any{
		"run":                 s.Run,
		"project":             s.Project,
		"results_json":        s.ResultsJSON,
		"total_specs":         s.TotalSpecs,
		"resolved_cases":      s.ResolvedCases,
		"skipped_no_code":     s.SkippedNoCode,
		"attachments_ok":      s.AttachmentsOK,
		"attachments_err":     s.AttachmentsErr,
		"steps_patched":       s.StepsPatched,
		"bugs_attached":       s.BugsAttached,
		"bugs_already_linked": s.BugsAlready,
		"bugs_err":            s.BugsErr,
		"dry_run":             s.DryRun,

		"precondition_steps_patched":       s.PreconditionStepsPatched,
		"precondition_steps_unknown":       s.PreconditionStepsUnknown,
		"precondition_steps_unsupported":   s.PreconditionStepsUnsupported,
		"precondition_steps_title_skipped": s.PreconditionStepsTitleSkipped,
		"warnings":                         warningsOrEmpty(s.Warnings),
	}
	if riNoPPaths {
		// --no-precondition-paths is the pre-OB-1150 behaviour, report
		// included: v0.13.0's keys, known-bug counters and all.
		for _, k := range []string{"precondition_steps_patched", "precondition_steps_unknown", "precondition_steps_unsupported", "precondition_steps_title_skipped", "warnings"} {
			delete(m, k)
		}
	}
	return m
}

// warningsOrEmpty keeps "warnings" a JSON array even when there are none, so
// a CI script can read its length without a null check.
func warningsOrEmpty(w []string) []string {
	if w == nil {
		return []string{}
	}
	return w
}

func summaryHuman(s importSummary) string {
	prefix := "imported"
	if s.DryRun {
		prefix = "dry-run: would import"
	}
	line := fmt.Sprintf("%s run=%s specs=%d resolved=%d skipped=%d attachments=%d errors=%d steps=%d bugs=%d bug_errors=%d",
		prefix, s.Run, s.TotalSpecs, s.ResolvedCases, s.SkippedNoCode,
		s.AttachmentsOK, s.AttachmentsErr, s.StepsPatched, s.BugsAttached, s.BugsErr)
	// Appended only when there is something to say, so the line an import
	// without P-steps prints is the one it printed before OB-1150.
	if s.PreconditionStepsPatched > 0 || len(s.Warnings) > 0 {
		line += fmt.Sprintf(" p_steps=%d", s.PreconditionStepsPatched)
		if s.PreconditionStepsTitleSkipped > 0 {
			line += fmt.Sprintf(" p_steps_title_skipped=%d", s.PreconditionStepsTitleSkipped)
		}
		line += fmt.Sprintf(" warnings=%d", len(s.Warnings))
	}
	return line
}

// preconditionStepState is what one import learns about the server's P-step
// support: once it has rejected a path as a malformed step_id, it predates
// P-steps, and the remaining P-steps are counted rather than sent.
type preconditionStepState struct {
	unsupported bool
}

// importPreconditionStep sends one P-step result by path (OB-1150). Nothing in
// here fails the import: an unknown path, a group path and a server without
// P-step support are warnings, and any other error is reported the way a
// failed main-step PATCH is.
func importPreconditionStep(
	ctx context.Context,
	client *api.Client,
	stderr io.Writer,
	runID, code string,
	step playwright.PreconditionStepResult,
	redact *playwright.Redactor,
	summary *importSummary,
	st *preconditionStepState,
) (sent bool) {
	if riDryRun {
		fmt.Fprintf(stderr, "would PATCH %s step %s status=%s\n", code, step.Path, step.Status)
		return false
	}
	if st.unsupported {
		summary.PreconditionStepsUnsupported++
		return false
	}
	err := client.UpdateRunCasePreconditionStep(ctx, api.UpdateRunCasePreconditionStepRequest{
		RunID:     runID,
		ShortCode: code,
		Path:      step.Path,
		Status:    step.Status,
		Comment:   redact.Apply(playwright.StripANSI(step.Comment)),
	})
	if err == nil {
		summary.PreconditionStepsPatched++
		return true
	}
	// From here on the request was sent and refused, or its answer lost: it
	// counts as sent, since a timeout or a 5xx can follow a commit.
	switch api.ClassifyPreconditionStepError(err) {
	case api.PreconditionStepErrUnknownPath:
		summary.PreconditionStepsUnknown++
		warnf(stderr, summary, redact, code, "step %q: the run case has no precondition step %s; skipped", step.Title, step.Path)
	case api.PreconditionStepErrGroupPath:
		summary.PreconditionStepsUnknown++
		if step.Status == "failed" {
			// A group helper that failed before any of its steps ran has no
			// P-step below it in results.json, so it looked like a leaf.
			// Its steps may well be titled P1.1 …; they just never ran.
			warnf(stderr, summary, redact, code, "step group %s failed before any of its steps ran, so none of them is marked failed: %s",
				step.Path, playwright.FirstLine(step.Comment))
			return true
		}
		warnf(stderr, summary, redact, code, "step %q: %s is a step group, whose status comes from its steps; title its steps %s.1, %s.2 … to report them; skipped",
			step.Title, step.Path, step.Path, step.Path)
	case api.PreconditionStepErrUnsupported:
		st.unsupported = true
		summary.PreconditionStepsUnsupported++
	default:
		fmt.Fprintf(stderr, "%s step %s: PATCH: %v\n", code, step.Path, err)
	}
	return true
}

// checkPreconditionTitles returns the P-step results of one case that may be
// sent: those of every top-level group whose P-step titles all match the run
// case's Preconditions snapshot (OB-1159; the rules are in
// playwright.CheckPreconditionTitles). A group with a mismatch sends none of
// its results and is one warning, naming the first mismatched path and both
// texts. A snapshot that cannot be read is no evidence the titles match, so
// that case sends nothing by path.
//
// --dry-run calls no API, so it reads no snapshot: it says which groups the
// import will check and lists every P-step as it would be sent.
func checkPreconditionTitles(
	ctx context.Context,
	client *api.Client,
	stderr io.Writer,
	runOf func() runRef, // called only once a snapshot is to be read
	code string,
	plan playwright.StepPlan,
	redact *playwright.Redactor,
	summary *importSummary,
	st *preconditionStepState,
) []playwright.PreconditionStepResult {
	if riDryRun {
		var groups []string
		seen := map[string]bool{}
		for _, o := range plan.Occurrences {
			if g := playwright.PreconditionGroupOf(o.Path); !seen[g] {
				seen[g] = true
				groups = append(groups, g)
			}
		}
		fmt.Fprintf(stderr, "would check %s's P-step titles against the run case's snapshot (groups %s) and send only the groups that match\n",
			code, strings.Join(groups, ", "))
		return plan.Precondition
	}
	if st.unsupported {
		// Nothing is sent by path to this server; the import counts them.
		return plan.Precondition
	}
	run := runOf()
	if run.err != nil {
		summary.PreconditionStepsTitleSkipped += len(plan.Precondition)
		warnf(stderr, summary, redact, code,
			"--run %s is a run key, and the run UUID needed to read the run case's precondition steps (to check the P-step titles) is unknown: %s; so none of its %d P-step result(s) is sent. Pass --no-precondition-title-check to send them by path without the check",
			summary.Run, playwright.FirstLine(run.err.Error()), len(plan.Precondition))
		return nil
	}
	rows, err := client.GetRunCasePreconditionSteps(ctx, run.id, code)
	if err != nil {
		summary.PreconditionStepsTitleSkipped += len(plan.Precondition)
		warnf(stderr, summary, redact, code,
			"could not read the run case's precondition steps to check the P-step titles, so none of its %d P-step result(s) is sent: %s. Pass --no-precondition-title-check to send them by path without the check",
			len(plan.Precondition), playwright.FirstLine(err.Error()))
		return nil
	}
	snapshot := make([]playwright.SnapshotRow, 0, len(rows))
	for _, r := range rows {
		snapshot = append(snapshot, playwright.SnapshotRow{Path: r.Path, Kind: r.Kind, Name: r.Name, Action: r.Action, Expected: r.Expected})
	}
	mismatches := playwright.CheckPreconditionTitles(plan.Occurrences, snapshot)
	if len(mismatches) == 0 {
		return plan.Precondition
	}
	skip := map[string]bool{}
	for _, m := range mismatches {
		skip[m.Group] = true
	}
	inGroup := map[string]int{}
	sendable := map[string]bool{}
	kept := make([]playwright.PreconditionStepResult, 0, len(plan.Precondition))
	for _, p := range plan.Precondition {
		sendable[p.Path] = true
		if g := playwright.PreconditionGroupOf(p.Path); skip[g] {
			inGroup[g]++
			continue
		}
		kept = append(kept, p)
	}
	for _, m := range mismatches {
		summary.PreconditionStepsTitleSkipped += inGroup[m.Group]
		f := m.First
		var what string
		var args []any
		switch {
		case f.Missing:
			what, args = "step '%s': step group %s has no precondition step at %s in the run case", []any{playwright.StripANSI(f.Title), m.Group, f.Path}
		case f.NotAStep:
			what, args = "step '%s': %s is a step group in the run case ('%s'), but a step with no P-steps under it in the test", []any{playwright.StripANSI(f.Title), f.Path, f.WantRaw}
		case f.NotAGroup:
			what, args = "step '%s': %s is a step in the run case, but has P-steps under it in the test (the run case's step: '%s')", []any{playwright.StripANSI(f.Title), f.Path, f.WantRaw}
		default:
			what, args = "step %s: the test's title '%s' does not match the run case's '%s'", []any{f.Path, playwright.StripANSI(f.Title), f.WantRaw}
		}
		// Counted as the withheld results are: distinct step paths that
		// would have been sent, so the two numbers cannot contradict.
		differ := 0
		for _, sp := range m.StepPaths {
			if sendable[sp] {
				differ++
			}
		}
		if differ > 0 {
			what += fmt.Sprintf("; %d of step group %s's %d P-step result(s) differ from the run case, so none of them is sent", differ, m.Group, inGroup[m.Group])
		} else {
			what += fmt.Sprintf("; so none of step group %s's %d P-step result(s) is sent", m.Group, inGroup[m.Group])
		}
		warnf(stderr, summary, redact, code,
			what+". Regenerate the group's helper, or pass --no-precondition-title-check if the titles differ on purpose",
			args...)
	}
	return kept
}

// runRef is the run UUID a snapshot read is addressed by, or why there is
// none.
type runRef struct {
	id  string
	err error
}

// runUUIDState resolves --run to the run's UUID at most once per import, and
// only when a case needs it: GetTestRunCase takes a run UUID only, and a case
// whose status PATCH failed (or whose answer carried no run_id) has no UUID
// of its own. The UUID the case PATCH answered is the run its writes landed
// in, so it wins for that case. When a resolved key and a PATCH's answer name
// different runs, that is said once, whichever came first.
//
// A resolution is kept for the import when it succeeded or the key is not
// among the project's runs. Any other failure (a timeout, a 5xx) is not: the
// next case that needs it tries again, up to maxRunResolveTries in all.
type runUUIDState struct {
	resolved bool   // id or err is final
	id       string // the resolved UUID
	err      error  // final: api.ErrRunNotFound
	tries    int
	lastErr  error  // the last transient failure
	patchID  string // the first run UUID a case PATCH answered
	warned   bool
}

const maxRunResolveTries = 3

func (st *runUUIDState) forCase(ctx context.Context, client *api.Client, stderr io.Writer, summary *importSummary, redact *playwright.Redactor, projectID, runID, caseRunID string) runRef {
	if caseRunID != "" {
		if st.patchID == "" {
			st.patchID = caseRunID
		}
		st.crossCheck(stderr, summary, redact, runID)
		return runRef{id: caseRunID}
	}
	if !st.resolved {
		if st.tries >= maxRunResolveTries {
			return runRef{err: st.lastErr}
		}
		st.tries++
		id, err := client.ResolveRunID(ctx, projectID, runID)
		if err != nil && !errors.Is(err, api.ErrRunNotFound) {
			st.lastErr = err
			return runRef{err: err}
		}
		st.resolved, st.id, st.err = true, id, err
		st.crossCheck(stderr, summary, redact, runID)
	}
	return runRef{id: st.id, err: st.err}
}

// crossCheck warns, once, when --run resolved to another run than a case
// PATCH answered.
func (st *runUUIDState) crossCheck(stderr io.Writer, summary *importSummary, redact *playwright.Redactor, runID string) {
	if st.warned || !st.resolved || st.err != nil || st.patchID == "" || strings.EqualFold(st.id, st.patchID) {
		return
	}
	st.warned = true
	warnf(stderr, summary, redact, "",
		"--run %s resolved to run %s, but the server answered run %s to a case status update; each case's P-step titles are checked against the run its update answered, or run %s when it answered none",
		runID, st.id, st.patchID, st.id)
}

// warnf records a warning in the summary and prints it. Every warning goes
// through the redactor here, once, because warnings end up in CI logs and in
// the --json report: a step title or error message quoted in one may carry a
// secret. The short code is put in front after redaction, so a redacted
// warning still says which case it is about. code "" means no prefix.
func warnf(stderr io.Writer, summary *importSummary, redact *playwright.Redactor, code, format string, args ...any) {
	// Each text argument is cleaned and redacted as it is, BEFORE %q or any
	// other verb rewrites it: quoting turns " into \" and a newline into
	// \n, and a user's --redact pattern was written for the raw text.
	// Colour codes go first (StripANSI, as before), so one inside a secret
	// cannot hide it. Every other terminal control goes AFTER redaction
	// (StripControl, OB-1159: a warning may quote text written in the
	// dashboard, and it is printed to a terminal): it turns line breaks into
	// spaces, and the redactor matches line by line, so a --redact pattern
	// anchored to a line (^…$) must see the lines as they were.
	for i, a := range args {
		if t, ok := a.(string); ok {
			args[i] = playwright.StripControl(redact.Apply(playwright.StripANSI(t)))
		}
	}
	msg := playwright.StripControl(redact.Apply(fmt.Sprintf(format, args...)))
	if code != "" {
		msg = code + ": " + msg
	}
	summary.Warnings = append(summary.Warnings, msg)
	fmt.Fprintf(stderr, "warning: %s\n", msg)
}
