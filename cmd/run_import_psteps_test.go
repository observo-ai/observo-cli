package cmd

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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
		"--run", "RUN-42", "--project", "proj-uuid",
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
	if got := summaryHuman(s); got != "imported run=RUN-1 specs=2 resolved=1 skipped=0 attachments=0 errors=0 steps=3" {
		t.Errorf("human summary changed: %q", got)
	}
	s.PreconditionStepsPatched = 2
	s.Warnings = []string{"w"}
	if got := summaryHuman(s); !strings.HasSuffix(got, " p_steps=2 warnings=1") {
		t.Errorf("human summary: %q", got)
	}
}
