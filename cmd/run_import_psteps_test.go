package cmd

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// OB-1150: run import sends a step titled with a precondition path to the run
// case's shared step at that path, keeps numbering the case's own steps as
// before, and turns a path the run case does not have into a warning.

// pStepResultsJSON is one passing case OB-7 whose steps mix a group helper,
// numbered steps, a helper inside a numbered step and a path the run case
// does not have (P9.9).
const pStepResultsJSON = `{
  "config": {"rootDir": ""},
  "suites": [{
    "title": "checkout.spec.ts",
    "specs": [{
      "title": "OB-7 checkout",
      "ok": false,
      "tests": [{"results": [{"status": "failed", "steps": [
        {"title": "P1 Login and token", "category": "test.step", "steps": [
          {"title": "P1.1 Open sign-in", "category": "test.step"},
          {"title": "P1.2 Refresh token", "category": "test.step", "error": {"message": "session expired"}}
        ]},
        {"title": "Open cart", "category": "test.step"},
        {"title": "Checkout", "category": "test.step", "steps": [
          {"title": "P9.9 Not in this case", "category": "test.step"}
        ]},
        {"title": "Pay", "category": "test.step", "error": {"message": "declined"}}
      ]}]}]
    }]
  }]
}`

// noPStepResultsJSON has no path-titled step: the pre-OB-1150 shape.
const noPStepResultsJSON = `{
  "config": {"rootDir": ""},
  "suites": [{
    "title": "s",
    "specs": [{
      "title": "OB-7 transfer",
      "ok": true,
      "tests": [{"results": [{"status": "passed", "steps": [
        {"title": "Prepare data", "category": "test.step", "steps": [
          {"title": "nested", "category": "test.step"}
        ]},
        {"title": "expect", "category": "expect"},
        {"title": "P2P transfer", "category": "test.step"},
        {"title": "Check balance", "category": "test.step"}
      ]}]}]
    }]
  }]
}`

func runImportAgainst(t *testing.T, srvURL, results string) (map[string]any, string) {
	t.Helper()
	return runImportAgainstRun(t, srvURL, results, "RUN-42")
}

func runImportAgainstRun(t *testing.T, srvURL, results, run string) (map[string]any, string) {
	t.Helper()
	resetRunImportFlags()
	resetRootFlags()
	dir := t.TempDir()
	resultsPath := filepath.Join(dir, "results.json")
	if err := os.WriteFile(resultsPath, []byte(results), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	rootCmd.SetOut(&stdout)
	rootCmd.SetErr(&stderr)
	rootCmd.SetArgs([]string{
		"--api-key", "k", "--base-url", srvURL, "--json",
		"run", "import", "--from", "playwright",
		"--run", run, "--project", "proj-uuid",
		"--results-json", resultsPath,
		dir,
	})
	if err := rootCmd.Execute(); err != nil {
		t.Fatalf("import must not fail: %v\nstderr: %s", err, stderr.String())
	}
	var summary map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &summary); err != nil {
		t.Fatalf("summary JSON: %v\n%s", err, stdout.String())
	}
	return summary, stderr.String()
}

// stepCalls returns "PATH status" for every step PATCH, in order.
func stepCalls(calls []mockCall) []string {
	var out []string
	for _, c := range calls {
		if c.Method == "PATCH" && strings.Contains(c.Path, "/steps/") {
			out = append(out, strings.TrimPrefix(c.Path, "/api/runs/RUN-42/cases/OB-7/steps/")+" "+c.Body["status"].(string))
		}
	}
	return out
}

func grpcErr(code int, msg string) map[string]any {
	return map[string]any{"code": code, "message": msg, "details": []any{}}
}

func TestRunImport_E2E_PathStepsGoToTheirPathAndUnknownPathWarns(t *testing.T) {
	ms := &mockServer{}
	srv := httptest.NewServer(ms.handler(t, func(c mockCall) (int, any) {
		if strings.HasSuffix(c.Path, "/steps/P9.9") {
			return http.StatusNotFound, grpcErr(5, "precondition step not found in this run case")
		}
		return http.StatusOK, map[string]any{}
	}))
	defer srv.Close()

	summary, stderr := runImportAgainst(t, srv.URL, pStepResultsJSON)

	// Main steps keep their numbers among themselves; P-steps go by path; the
	// group's own step (P1) is not sent.
	want := []string{
		"1 passed", "2 passed", "3 failed",
		"P1.1 passed", "P1.2 failed", "P9.9 passed",
	}
	if got := stepCalls(ms.Calls()); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("step PATCHes:\n got %v\nwant %v", got, want)
	}
	for _, c := range ms.Calls() {
		if strings.HasSuffix(c.Path, "/steps/P1.2") && c.Body["comment"] != "session expired" {
			t.Errorf("P1.2 comment: %v", c.Body)
		}
		if strings.HasSuffix(c.Path, "/steps/4") {
			t.Errorf("a P-step took a main step number: %s", c.Path)
		}
	}

	if summary["steps_patched"] != float64(3) {
		t.Errorf("steps_patched = %v, want 3 (main steps only)", summary["steps_patched"])
	}
	if summary["precondition_steps_patched"] != float64(2) {
		t.Errorf("precondition_steps_patched = %v, want 2", summary["precondition_steps_patched"])
	}
	if summary["precondition_steps_unknown"] != float64(1) {
		t.Errorf("precondition_steps_unknown = %v, want 1", summary["precondition_steps_unknown"])
	}
	warnings, _ := summary["warnings"].([]any)
	if len(warnings) != 1 || !strings.Contains(warnings[0].(string), "P9.9") {
		t.Errorf("warnings = %v, want one naming P9.9", summary["warnings"])
	}
	if !strings.Contains(stderr, "warning:") || !strings.Contains(stderr, "P9.9") {
		t.Errorf("stderr must carry the warning; got %s", stderr)
	}
}

// A server from before P-steps rejects a path as a malformed step_id. The
// import says so once, stops sending paths, and imports everything else.
func TestRunImport_E2E_ServerWithoutPathSupportWarnsOnceAndImportsTheRest(t *testing.T) {
	ms := &mockServer{}
	srv := httptest.NewServer(ms.handler(t, func(c mockCall) (int, any) {
		if strings.Contains(c.Path, "/steps/P") {
			return http.StatusBadRequest, grpcErr(3, "invalid step_id: must be UUID or positive step_number")
		}
		return http.StatusOK, map[string]any{}
	}))
	defer srv.Close()

	summary, _ := runImportAgainst(t, srv.URL, pStepResultsJSON)

	want := []string{"1 passed", "2 passed", "3 failed", "P1.1 passed"}
	if got := stepCalls(ms.Calls()); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("step PATCHes:\n got %v\nwant %v", got, want)
	}
	if summary["steps_patched"] != float64(3) {
		t.Errorf("steps_patched = %v, want 3", summary["steps_patched"])
	}
	if summary["precondition_steps_unsupported"] != float64(3) {
		t.Errorf("precondition_steps_unsupported = %v, want 3", summary["precondition_steps_unsupported"])
	}
	warnings, _ := summary["warnings"].([]any)
	if len(warnings) != 1 || !strings.Contains(warnings[0].(string), "does not accept precondition paths") {
		t.Errorf("warnings = %v, want exactly one about the server", summary["warnings"])
	}
}

func TestRunImport_E2E_GroupPathIsAWarning(t *testing.T) {
	ms := &mockServer{}
	srv := httptest.NewServer(ms.handler(t, func(c mockCall) (int, any) {
		if strings.HasSuffix(c.Path, "/steps/P2") {
			return http.StatusBadRequest, grpcErr(9, "P2 is a step group: its status is derived from its steps and cannot be set")
		}
		return http.StatusOK, map[string]any{}
	}))
	defer srv.Close()

	results := strings.Replace(noPStepResultsJSON, `"Check balance"`, `"P2 Seed basket"`, 1)
	summary, _ := runImportAgainst(t, srv.URL, results)
	if summary["precondition_steps_unknown"] != float64(1) {
		t.Errorf("precondition_steps_unknown = %v, want 1", summary["precondition_steps_unknown"])
	}
	warnings, _ := summary["warnings"].([]any)
	if len(warnings) != 1 || !strings.Contains(warnings[0].(string), "step group") {
		t.Errorf("warnings = %v", summary["warnings"])
	}
}

// Regression: with no path-titled step, the step PATCHes are the ones run
// import made before OB-1150, and the summary reports no P-step activity.
func TestRunImport_E2E_StepsWithoutPathsAreNumberedAsBefore(t *testing.T) {
	ms := &mockServer{}
	srv := httptest.NewServer(ms.handler(t, nil))
	defer srv.Close()

	summary, _ := runImportAgainst(t, srv.URL, noPStepResultsJSON)

	want := []string{"1 passed", "2 passed", "3 passed"}
	if got := stepCalls(ms.Calls()); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("step PATCHes:\n got %v\nwant %v", got, want)
	}
	if summary["steps_patched"] != float64(3) || summary["precondition_steps_patched"] != float64(0) {
		t.Errorf("summary: %v", summary)
	}
	if w, _ := summary["warnings"].([]any); len(w) != 0 {
		t.Errorf("warnings: %v", w)
	}
}

func TestSummaryHuman_UnchangedWithoutPathSteps(t *testing.T) {
	s := importSummary{Run: "RUN-1", TotalSpecs: 2, ResolvedCases: 1, StepsPatched: 3}
	if got := summaryHuman(s); got != "imported run=RUN-1 specs=2 resolved=1 skipped=0 attachments=0 errors=0 steps=3 bugs=0 bug_errors=0" {
		t.Errorf("human summary changed: %q", got)
	}
	s.PreconditionStepsPatched = 2
	s.Warnings = []string{"w"}
	if got := summaryHuman(s); !strings.HasSuffix(got, " p_steps=2 warnings=1") {
		t.Errorf("human summary: %q", got)
	}
}

// rawServer answers 200 {} to everything and records "METHOD PATH BODY".
func rawServer(t *testing.T, calls *[]string, mu *sync.Mutex) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		*calls = append(*calls, r.Method+" "+r.URL.Path+" "+string(b))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(caseRunCaseOr(r.Method, r.URL.Path, map[string]any{}))
	}))
}

// Captured from the v0.12.2 binary (git d10b0b2) importing pStepResultsJSON
// against a recording server: the requests, the --json report and the human
// line. --no-precondition-paths must reproduce them byte for byte. The report
// was re-captured from the v0.13.0 binary (git 40d88ad, OB-1163), the last
// release before OB-1150: it adds the known-bug counters, and the requests
// are v0.12.2's unchanged.
var v0122Requests = []string{
	`PATCH /api/runs/RUN-42/cases/OB-7 {"status":"failed"}`,
	`PATCH /api/runs/RUN-42/cases/OB-7/steps/1 {"status":"passed"}`,
	`PATCH /api/runs/RUN-42/cases/OB-7/steps/2 {"status":"passed"}`,
	`PATCH /api/runs/RUN-42/cases/OB-7/steps/3 {"status":"passed"}`,
	`PATCH /api/runs/RUN-42/cases/OB-7/steps/4 {"status":"failed","comment":"declined"}`,
}

const v0122JSONReport = `{
  "attachments_err": 0,
  "attachments_ok": 0,
  "bugs_already_linked": 0,
  "bugs_attached": 0,
  "bugs_err": 0,
  "dry_run": false,
  "project": "proj-uuid",
  "resolved_cases": 1,
  "results_json": "RESULTS_JSON",
  "run": "RUN-42",
  "skipped_no_code": 0,
  "steps_patched": 4,
  "total_specs": 1
}
`

const v0122HumanLine = "imported run=RUN-42 specs=1 resolved=1 skipped=0 attachments=0 errors=0 steps=4 bugs=0 bug_errors=0\n"

func TestRunImport_E2E_NoPreconditionPathsIsByteIdenticalToV0130(t *testing.T) {
	for _, jsonMode := range []bool{true, false} {
		resetRunImportFlags()
		resetRootFlags()
		var calls []string
		var mu sync.Mutex
		srv := rawServer(t, &calls, &mu)

		dir := t.TempDir()
		resultsPath := filepath.Join(dir, "results.json")
		if err := os.WriteFile(resultsPath, []byte(pStepResultsJSON), 0o644); err != nil {
			t.Fatal(err)
		}
		args := []string{"--api-key", "k", "--base-url", srv.URL}
		if jsonMode {
			args = append(args, "--json")
		}
		args = append(args, "run", "import", "--from", "playwright",
			"--run", "RUN-42", "--project", "proj-uuid",
			"--results-json", resultsPath, "--no-precondition-paths", dir)
		var stdout, stderr bytes.Buffer
		rootCmd.SetOut(&stdout)
		rootCmd.SetErr(&stderr)
		rootCmd.SetArgs(args)
		if err := rootCmd.Execute(); err != nil {
			t.Fatalf("Execute: %v", err)
		}
		srv.Close()

		if strings.Join(calls, "\n") != strings.Join(v0122Requests, "\n") {
			t.Errorf("json=%v requests:\n got %s\nwant %s", jsonMode, strings.Join(calls, "\n"), strings.Join(v0122Requests, "\n"))
		}
		want := v0122HumanLine
		if jsonMode {
			want = strings.Replace(v0122JSONReport, "RESULTS_JSON", resultsPath, 1)
		}
		if stdout.String() != want {
			t.Errorf("json=%v report:\n got %q\nwant %q", jsonMode, stdout.String(), want)
		}
		if stderr.Len() != 0 {
			t.Errorf("json=%v stderr: %q", jsonMode, stderr.String())
		}
	}
}

func readRealFixture(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../internal/playwright/testdata/results-real-psteps.json")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// stepCallsOf is stepCalls for any case code.
func stepCallsOf(calls []mockCall, code string) []string {
	var out []string
	prefix := "/api/runs/RUN-42/cases/" + code + "/steps/"
	for _, c := range calls {
		if c.Method == "PATCH" && strings.HasPrefix(c.Path, prefix) {
			out = append(out, strings.TrimPrefix(c.Path, prefix)+" "+c.Body["status"].(string))
		}
	}
	return out
}

// On a report written by Playwright's own JSON reporter (no "category" on any
// step), main steps are numbered and P-steps go by path. v0.12.2 sent no step
// PATCH at all for this file.
func TestRunImport_E2E_RealReporterOutput(t *testing.T) {
	ms := &mockServer{}
	srv := httptest.NewServer(ms.handler(t, func(c mockCall) (int, any) {
		if strings.HasSuffix(c.Path, "/cases/OB-9/steps/P1") {
			return http.StatusBadRequest, grpcErr(9, "P1 is a step group: its status is derived from its steps and cannot be set")
		}
		if strings.HasSuffix(c.Path, ":upload") {
			return http.StatusOK, map[string]any{"attachment": map[string]any{"id": "a"}}
		}
		return http.StatusOK, map[string]any{}
	}))
	defer srv.Close()

	summary, stderr := runImportAgainst(t, srv.URL, readRealFixture(t))
	calls := ms.Calls()

	if got, want := stepCallsOf(calls, "OB-7"), []string{"1 passed", "2 passed", "3 passed", "4 failed", "P1.1 passed", "P1.2 passed", "P2.1 passed"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("OB-7 steps:\n got %v\nwant %v", got, want)
	}
	if got, want := stepCallsOf(calls, "OB-8"), []string{"P1.1 passed"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("OB-8 steps: got %v want %v", got, want)
	}
	if got, want := stepCallsOf(calls, "OB-9"), []string{"P1 failed"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("OB-9 steps: got %v want %v", got, want)
	}
	if summary["steps_patched"] != float64(4) || summary["precondition_steps_patched"] != float64(4) {
		t.Errorf("summary: %v", summary)
	}
	warnings, _ := summary["warnings"].([]any)
	var joined []string
	for _, w := range warnings {
		joined = append(joined, w.(string))
	}
	all := strings.Join(joined, "\n")
	if len(warnings) != 2 ||
		!strings.Contains(all, "OB-8: step group P1 failed outside its steps") ||
		!strings.Contains(all, "OB-9: step group P1 failed before any of its steps ran") {
		t.Errorf("warnings:\n%s", all)
	}
	if strings.Contains(all, "title its steps") {
		t.Errorf("a group that failed early must not be told to title its steps:\n%s", all)
	}
	if strings.Contains(all, "\x1b") || strings.Contains(stderr, "warning: OB-9") == false {
		t.Errorf("warnings must be plain text and printed; stderr: %s", stderr)
	}
}

// The real fixture's error messages carry Playwright's terminal colour codes.
// Neither a step comment nor failure.json may send them: the dashboard renders
// both verbatim.
func TestRunImport_E2E_NoTerminalColourCodesReachTheServer(t *testing.T) {
	if !strings.Contains(readRealFixture(t), `\u001b[`) {
		t.Fatal("fixture no longer carries colour codes; this test would prove nothing")
	}
	var raw []string
	var mu sync.Mutex
	srv := rawServer(t, &raw, &mu)
	defer srv.Close()
	runImportAgainst(t, srv.URL, readRealFixture(t))

	sawComment, sawFailure := false, false
	for _, line := range raw {
		at := strings.Index(line, "{")
		if at < 0 {
			continue // a bodiless read (the OB-1159 snapshot GET)
		}
		body := line[at:]
		var m map[string]any
		if err := json.Unmarshal([]byte(body), &m); err != nil {
			continue
		}
		text := body
		if c, ok := m["content"].(string); ok {
			dec, err := base64.StdEncoding.DecodeString(c)
			if err != nil {
				t.Fatal(err)
			}
			text = string(dec)
			sawFailure = true
		}
		if strings.HasSuffix(strings.Fields(line)[1], "/steps/4") {
			sawComment = true
			if !strings.Contains(m["comment"].(string), "Expected: 2") {
				t.Errorf("step 4 comment lost its text: %q", m["comment"])
			}
		}
		if strings.Contains(text, "\x1b") || strings.Contains(text, `\u001b`) {
			t.Errorf("colour codes sent: %s", line[:min(len(line), 200)])
		}
	}
	if !sawComment || !sawFailure {
		t.Errorf("expected a step comment and a failure.json upload; saw comment=%v failure=%v", sawComment, sawFailure)
	}
}

// Codes are stripped BEFORE redaction, so a code inside a secret cannot hide
// it from the redactor.
func TestRunImport_E2E_ColourCodeCannotSplitASecretPastTheRedactor(t *testing.T) {
	results := strings.Replace(noPStepResultsJSON,
		`{"title": "Check balance", "category": "test.step"}`,
		`{"title": "Check balance", "category": "test.step", "error": {"message": "pass\u001b[1mword=hunter2"}}`, 1)
	if results == noPStepResultsJSON {
		t.Fatal("fixture edit did not apply")
	}
	ms := &mockServer{}
	srv := httptest.NewServer(ms.handler(t, nil))
	defer srv.Close()
	runImportAgainst(t, srv.URL, results)
	for _, c := range ms.Calls() {
		if strings.HasSuffix(c.Path, "/steps/3") {
			if got := c.Body["comment"]; got != "<redacted by observo>" {
				t.Errorf("comment = %q, want it redacted", got)
			}
			return
		}
	}
	t.Error("no PATCH for step 3")
}

// verdictServer models the case-status writes the server makes, so a test can
// assert the verdict a run case ends with (server/gapi, OB-1143):
//   - PATCH …/cases/{code} sets the status;
//   - a failed step of the case sets the case to failed, whatever it was;
//   - a failed shared step (…/steps/P…) takes a passed case to in_progress.
type verdictServer struct {
	mu      sync.Mutex
	verdict map[string]string
	calls   []string
	// preOB1143 models the older server: once every one of totalSteps main
	// steps is passed, the case is promoted to passed unconditionally.
	preOB1143  bool
	totalSteps int
	steps      map[string]string
	// lostAnswer: a failed step is committed, but the client gets a 409.
	lostAnswer bool
}

func (v *verdictServer) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(b, &body)
		st, _ := body["status"].(string)
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/runs/RUN-42/cases/"), "/")
		v.mu.Lock()
		v.calls = append(v.calls, r.Method+" "+r.URL.Path+" "+st)
		code := parts[0]
		switch {
		case r.Method != "PATCH":
		case len(parts) == 1:
			v.verdict[code] = st
		case len(parts) == 3 && strings.HasPrefix(parts[2], "P"):
			if st == "failed" && v.verdict[code] == "passed" {
				v.verdict[code] = "in_progress"
			}
		case len(parts) == 3:
			if st == "failed" {
				v.verdict[code] = "failed"
			}
			if v.steps == nil {
				v.steps = map[string]string{}
			}
			v.steps[parts[2]] = st
			if v.preOB1143 && len(v.steps) == v.totalSteps {
				all := true
				for _, x := range v.steps {
					all = all && x == "passed"
				}
				if all {
					v.verdict[code] = "passed"
				}
			}
		}
		lost := v.lostAnswer && st == "failed" && len(parts) == 3
		v.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if lost {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte("{}"))
			return
		}
		_ = json.NewEncoder(w).Encode(caseRunCaseOr(r.Method, r.URL.Path, map[string]any{}))
	})
}

func oneSpecResults(code, status, steps string) string {
	return `{"config": {"rootDir": ""}, "suites": [{"title": "s", "specs": [{
		"title": "` + code + ` t", "ok": true,
		"tests": [{"results": [{"status": "` + status + `", "steps": [` + steps + `]}]}]
	}]}]}`
}

func importVerdict(t *testing.T, results string) (*verdictServer, map[string]any) {
	t.Helper()
	return importVerdictWith(t, &verdictServer{}, results)
}

func importVerdictWith(t *testing.T, v *verdictServer, results string) (*verdictServer, map[string]any) {
	t.Helper()
	v.verdict = map[string]string{}
	srv := httptest.NewServer(v.handler())
	defer srv.Close()
	summary, _ := runImportAgainst(t, srv.URL, results)
	return v, summary
}

// MEDIUM (review round 2 #1): a test that passed although a step's error was
// caught keeps its passed verdict; the step is still recorded as failed.
func TestRunImport_E2E_CaughtStepErrorKeepsThePassedVerdict(t *testing.T) {
	v, _ := importVerdict(t, oneSpecResults("OB-7", "passed",
		`{"title": "Flaky probe", "error": {"message": "probe failed"}}, {"title": "After"}`))
	if got := v.verdict["OB-7"]; got != "passed" {
		t.Errorf("verdict = %q, want passed; calls:\n%s", got, strings.Join(v.calls, "\n"))
	}
	if !strings.Contains(strings.Join(v.calls, "\n"), "/steps/1 failed") {
		t.Errorf("the failed step must still be recorded as failed:\n%s", strings.Join(v.calls, "\n"))
	}
}

func TestRunImport_E2E_TimeoutInsideAStepKeepsTheBlockedVerdict(t *testing.T) {
	v, _ := importVerdict(t, oneSpecResults("OB-7", "timedOut",
		`{"title": "Slow", "error": {"message": "Test timeout of 1500ms exceeded."}}`))
	if got := v.verdict["OB-7"]; got != "blocked" {
		t.Errorf("verdict = %q, want blocked; calls:\n%s", got, strings.Join(v.calls, "\n"))
	}
}

func TestRunImport_E2E_FailedSharedStepKeepsThePassedVerdict(t *testing.T) {
	v, _ := importVerdict(t, oneSpecResults("OB-7", "passed",
		`{"title": "P1.1 Login", "error": {"message": "caught"}}, {"title": "Do it"}`))
	if got := v.verdict["OB-7"]; got != "passed" {
		t.Errorf("verdict = %q, want passed; calls:\n%s", got, strings.Join(v.calls, "\n"))
	}
}

// A failed test is not PATCHed twice: the steps cannot move a failed verdict.
func TestRunImport_E2E_FailedTestWritesItsVerdictOnce(t *testing.T) {
	v, _ := importVerdict(t, oneSpecResults("OB-7", "failed",
		`{"title": "Pay", "error": {"message": "declined"}}`))
	n := 0
	for _, c := range v.calls {
		if strings.HasSuffix(strings.Fields(c)[1], "/cases/OB-7") {
			n++
		}
	}
	if n != 1 || v.verdict["OB-7"] != "failed" {
		t.Errorf("case PATCHes = %d, verdict %q:\n%s", n, v.verdict["OB-7"], strings.Join(v.calls, "\n"))
	}
}

// LOW (round 2 #2): a skipped test sends no step status. A step that ran
// before test.skip(), or a test.step.skip(), has no error and would import as
// passed.
func TestRunImport_E2E_SkippedTestSendsNoSteps(t *testing.T) {
	v, summary := importVerdict(t, oneSpecResults("OB-7", "skipped",
		`{"title": "Ran first"}, {"title": "P1.1 Login"}`))
	for _, c := range v.calls {
		if strings.Contains(c, "/steps/") {
			t.Errorf("skipped test sent a step: %s", c)
		}
	}
	if v.verdict["OB-7"] != "skipped" || summary["steps_patched"] != float64(0) {
		t.Errorf("verdict %q, summary %v", v.verdict["OB-7"], summary)
	}
}

// LOW (round 2 #3): every warning is redacted, the unknown-path one included,
// and still names its case.
func TestRunImport_E2E_WarningsAreRedacted(t *testing.T) {
	ms := &mockServer{}
	srv := httptest.NewServer(ms.handler(t, func(c mockCall) (int, any) {
		if strings.Contains(c.Path, "/steps/P9") {
			return http.StatusNotFound, grpcErr(5, "precondition step not found in this run case")
		}
		return http.StatusOK, map[string]any{}
	}))
	defer srv.Close()
	summary, stderr := runImportAgainst(t, srv.URL, oneSpecResults("OB-7", "passed",
		`{"title": "P9 login with token=abc123"}`))
	warnings, _ := summary["warnings"].([]any)
	if len(warnings) != 1 || warnings[0] != `OB-7: step "<redacted by observo>": the run case has no precondition step P9; skipped` {
		t.Errorf("warnings = %v", warnings)
	}
	if strings.Contains(stderr, "abc123") {
		t.Errorf("secret printed: %s", stderr)
	}
}

// LOW (round 2 #4): P1 is a group when P1.2 is reported anywhere in the test,
// not only inside P1's own step.
func TestRunImport_E2E_SiblingSubPathMakesAGroup(t *testing.T) {
	v, summary := importVerdict(t, oneSpecResults("OB-7", "passed",
		`{"title": "P1 Login", "error": {"message": "x"}}, {"title": "P1.2 Refresh token"}`))
	for _, c := range v.calls {
		if strings.HasSuffix(strings.Fields(c)[1], "/steps/P1") {
			t.Errorf("P1 is a group and must not be sent: %s", c)
		}
	}
	warnings, _ := summary["warnings"].([]any)
	if len(warnings) != 1 || !strings.Contains(warnings[0].(string), "P1 is a step group in this test") {
		t.Errorf("warnings = %v", warnings)
	}
}

// Round 3 #1: on a server older than OB-1143, all steps passing promotes the
// case to passed whatever it was. A test that failed after its last step
// (an expect, an afterEach) keeps failed; one that timed out keeps blocked.
func TestRunImport_E2E_OldServerAllPassedPromotionDoesNotOverrideTheVerdict(t *testing.T) {
	for status, want := range map[string]string{"failed": "failed", "timedOut": "blocked"} {
		v, _ := importVerdictWith(t, &verdictServer{preOB1143: true, totalSteps: 2},
			oneSpecResults("OB-7", status, `{"title": "Open"}, {"title": "Submit"}`))
		if got := v.verdict["OB-7"]; got != want {
			t.Errorf("%s: verdict = %q, want %q; calls:\n%s", status, got, want, strings.Join(v.calls, "\n"))
		}
	}
}

// Round 3 #6: a failed step that the server committed while the client saw an
// error still moved the verdict, so the verdict is written again.
func TestRunImport_E2E_FailedStepWithALostAnswerStillReassertsTheVerdict(t *testing.T) {
	v, _ := importVerdictWith(t, &verdictServer{lostAnswer: true},
		oneSpecResults("OB-7", "passed", `{"title": "Probe", "error": {"message": "caught"}}, {"title": "After"}`))
	if got := v.verdict["OB-7"]; got != "passed" {
		t.Errorf("verdict = %q, want passed; calls:\n%s", got, strings.Join(v.calls, "\n"))
	}
}

// Round 3 #5: a --redact pattern written for the raw title still matches,
// although the warning quotes the title.
func TestRunImport_E2E_UserRedactPatternMatchesTheRawTitle(t *testing.T) {
	ms := &mockServer{}
	srv := httptest.NewServer(ms.handler(t, func(c mockCall) (int, any) {
		if strings.Contains(c.Path, "/steps/P9") {
			return http.StatusNotFound, grpcErr(5, "precondition step not found in this run case")
		}
		return http.StatusOK, map[string]any{}
	}))
	defer srv.Close()
	resetRunImportFlags()
	resetRootFlags()
	dir := t.TempDir()
	resultsPath := filepath.Join(dir, "results.json")
	_ = os.WriteFile(resultsPath, []byte(oneSpecResults("OB-7", "passed",
		`{"title": "P9 login {\"sessionId\":\"abc123\"}"}`)), 0o644)
	var stdout, stderr bytes.Buffer
	rootCmd.SetOut(&stdout)
	rootCmd.SetErr(&stderr)
	rootCmd.SetArgs([]string{"--api-key", "k", "--base-url", srv.URL, "--json",
		"run", "import", "--run", "RUN-42", "--project", "p", "--results-json", resultsPath,
		"--redact", `"sessionId":"`, dir})
	if err := rootCmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stdout.String()+stderr.String(), "abc123") {
		t.Errorf("session value leaked:\n%s\n%s", stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "redacted by observo") {
		t.Errorf("no redacted warning: %s", stdout.String())
	}
}

// Round 3 #4: a group-path step the planner drops counts like one the server
// refuses.
func TestRunImport_E2E_PlannerGroupDropCountsAsUnknown(t *testing.T) {
	_, summary := importVerdict(t, oneSpecResults("OB-7", "passed",
		`{"title": "P1 Login", "error": {"message": "x"}}, {"title": "P1.2 Refresh token"}`))
	if summary["precondition_steps_unknown"] != float64(1) {
		t.Errorf("precondition_steps_unknown = %v, want 1", summary["precondition_steps_unknown"])
	}
}

// OB-1150 with OB-1163: a failed test with a shared step and an `issue`
// annotation. Its only main step passed, so the verdict is written a second
// time after the steps (an older server would have promoted the case to
// passed). Both writes say failed, the status the case ends at, and the known
// bug is attached once; the P-step is reported by path; and both reports carry
// both sets of counters.
func TestRunImport_AFailedTestWithAPStepAndAnIssueAttachesTheBugOnce(t *testing.T) {
	const results = `{"suites":[{"title":"checkout.spec.ts","specs":[
	  {"title":"OB-7 checkout","ok":false,"tests":[{"status":"unexpected",
	    "annotations":[{"type":"issue","description":"OB-742"}],
	    "results":[{"status":"failed","retry":0,"steps":[
	      {"title":"P1.1 Open sign-in","category":"test.step"},
	      {"title":"Pay","category":"test.step"}
	    ]}]}]}
	]}]}`
	for _, jsonMode := range []bool{false, true} {
		resetRunImportFlags()
		resetRootFlags()
		s := &knownBugServer{linked: map[string]bool{}}
		var mu sync.Mutex
		var patches []string
		inner := s.handler()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "PATCH" {
				b, _ := io.ReadAll(r.Body)
				r.Body = io.NopCloser(bytes.NewReader(b))
				mu.Lock()
				patches = append(patches, r.URL.Path+" "+string(b))
				mu.Unlock()
			}
			inner.ServeHTTP(w, r)
		}))

		dir, path := writePlaywrightResults(t, results)
		args := []string{"--api-key", "k", "--base-url", srv.URL}
		if jsonMode {
			args = append(args, "--json")
		}
		args = append(args, "run", "import", "--from", "playwright", "--run", "RUN-42",
			"--project", "OB", "--results-json", path, dir)
		var stdout, stderr bytes.Buffer
		rootCmd.SetOut(&stdout)
		rootCmd.SetErr(&stderr)
		rootCmd.SetArgs(args)
		if err := rootCmd.Execute(); err != nil {
			t.Fatalf("json=%v import: %v\n%s", jsonMode, err, stderr.String())
		}
		srv.Close()

		wantPatches := []string{
			`/api/runs/RUN-42/cases/OB-7 {"status":"failed"}`,
			`/api/runs/RUN-42/cases/OB-7/steps/1 {"status":"passed"}`,
			`/api/runs/RUN-42/cases/OB-7/steps/P1.1 {"status":"passed"}`,
			`/api/runs/RUN-42/cases/OB-7 {"status":"failed"}`,
		}
		if got := strings.Join(patches, "\n"); got != strings.Join(wantPatches, "\n") {
			t.Errorf("json=%v PATCHes:\n%s\nwant:\n%s", jsonMode, got, strings.Join(wantPatches, "\n"))
		}
		if got := strings.Join(s.attached(), ","); got != "rc-OB-7 OB-742" {
			t.Errorf("json=%v attached %q; want OB-742 once on rc-OB-7", jsonMode, got)
		}

		if jsonMode {
			var rep map[string]any
			if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
				t.Fatalf("report: %v\n%s", err, stdout.String())
			}
			for k, want := range map[string]float64{
				"steps_patched": 1, "precondition_steps_patched": 1, "precondition_steps_unknown": 0,
				"bugs_attached": 1, "bugs_already_linked": 0, "bugs_err": 0,
			} {
				if rep[k] != want {
					t.Errorf("report %s = %v, want %v\n%s", k, rep[k], want, stdout.String())
				}
			}
		} else {
			want := "imported run=RUN-42 specs=1 resolved=1 skipped=0 attachments=0 errors=0 steps=1 bugs=1 bug_errors=0 p_steps=1 warnings=0\n"
			if stdout.String() != want {
				t.Errorf("human report:\n got %q\nwant %q", stdout.String(), want)
			}
		}
	}
}
