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

// OB-1159: before a P-step status is sent, its title is compared with the
// text of the run case's snapshot row at its path; a group with a mismatch
// sends none of its P-step statuses.

// ptRunUUID is what the case PATCH answers as run_case.run_id: the snapshot
// read is addressed by it, not by the RUN-42 key the import was given.
const ptRunUUID = testRunUUID

// ptSnapshot is the run case's Preconditions as the server has them now:
// P1 "Log in" with a nested group P1.3, and P2 "Seed basket".
var ptSnapshot = []map[string]any{
	{"path": "P1", "kind": "group", "name": "Log in"},
	{"path": "P1.1", "kind": "step", "action": "Open sign-in"},
	{"path": "P1.2", "kind": "step", "action": "Refresh   session\n"},
	{"path": "P1.3", "kind": "group", "name": "Two-factor"},
	{"path": "P1.3.1", "kind": "step", "action": "", "expected": "Code sent"},
	{"path": "P2", "kind": "group", "name": "Seed basket"},
	{"path": "P2.1", "kind": "step", "action": "Add item"},
}

// ptResults is one failed case OB-7 whose P-steps carry the given titles:
// t[0] P1 wrapper, t[1] P1.1, t[2] P1.2 (failed), t[3] P1.3 wrapper,
// t[4] P1.3.1, t[5] P2 wrapper, t[6] P2.1.
func ptResults(t ...string) string {
	q := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	return `{"config": {"rootDir": ""}, "suites": [{"title": "s", "specs": [{
		"title": "OB-7 checkout", "ok": false,
		"tests": [{"results": [{"status": "failed", "steps": [
			{"title": ` + q(t[0]) + `, "steps": [
				{"title": ` + q(t[1]) + `},
				{"title": ` + q(t[2]) + `, "error": {"message": "session expired"}},
				{"title": ` + q(t[3]) + `, "steps": [{"title": ` + q(t[4]) + `}]}
			]},
			{"title": "Open cart"},
			{"title": ` + q(t[5]) + `, "steps": [{"title": ` + q(t[6]) + `}]}
		]}]}]
	}]}]}`
}

var ptMatching = []string{
	"P1 Log in", "P1.1 Open sign-in", "P1.2 Refresh session",
	"P1.3 Two-factor", "P1.3.1 Code sent", "P2 Seed basket", "P2.1 Add item",
}

// ptServer answers the case PATCH with the run case (and its run UUID), the
// snapshot read with snapshot, and every other call with {}.
func ptServer(t *testing.T, ms *mockServer, snapshot []map[string]any) *httptest.Server {
	t.Helper()
	return httptest.NewServer(ms.handler(t, func(c mockCall) (int, any) {
		switch {
		case c.Method == "PATCH" && c.Path == "/api/runs/RUN-42/cases/OB-7":
			return http.StatusOK, map[string]any{"run_case": map[string]any{"id": "rc-1", "run_id": ptRunUUID}}
		case c.Method == "GET" && c.Path == "/api/runs/"+ptRunUUID+"/cases/OB-7":
			return http.StatusOK, map[string]any{"run_case": map[string]any{"id": "rc-1"}, "precondition_steps": snapshot}
		case c.Method == "GET":
			return http.StatusNotFound, grpcErr(5, "unexpected read "+c.Path)
		}
		return http.StatusOK, map[string]any{}
	}))
}

// pathCalls is the P-step PATCHes, "PATH status", in order.
func pathCalls(calls []mockCall) []string {
	var out []string
	for _, s := range stepCalls(calls) {
		if strings.HasPrefix(s, "P") {
			out = append(out, s)
		}
	}
	return out
}

func warningsOf(summary map[string]any) []string {
	ws, _ := summary["warnings"].([]any)
	out := make([]string, 0, len(ws))
	for _, w := range ws {
		out = append(out, w.(string))
	}
	return out
}

// The golden cases of the ticket's ACs: what is sent and what is said.
func TestRunImport_E2E_PStepTitleCheck_Golden(t *testing.T) {
	with := func(i int, title string) []string {
		ts := append([]string(nil), ptMatching...)
		ts[i] = title
		return ts
	}
	all := []string{"P1.1 passed", "P1.2 failed", "P1.3.1 passed", "P2.1 passed"}
	cases := []struct {
		name    string
		titles  []string
		snap    []map[string]any
		sent    []string
		skipped float64
		// warning: the single warning expected, by its parts; "" = none.
		warning []string
	}{
		{name: "match", titles: ptMatching, sent: all},
		{
			name: "separators", sent: all,
			titles: []string{
				"P1: Log in", "P1.1. Open sign-in", "P1.2:Refresh session",
				"P1.3:  Two-factor ", "P1.3.1\tCode sent", "P2 Seed basket", "P2.1: Add item",
			},
		},
		{
			// The group's steps were swapped in the case; the helper was not
			// regenerated. Neither of P1's statuses may land on the other's
			// step, and P1.3.1 (which matched) is P1's too.
			name:   "reordered group",
			titles: ptMatching,
			snap: func() []map[string]any {
				s := cloneSnap(ptSnapshot)
				s[1]["action"], s[2]["action"] = "Refresh session", "Open sign-in"
				return s
			}(),
			sent: []string{"P2.1 passed"}, skipped: 3,
			warning: []string{"OB-7: ", "P1.1", "'P1.1 Open sign-in'", "'Refresh session'", "2 of step group P1's 3 P-step result(s) differ from the run case, so none of them is sent"},
		},
		{
			// A step was inserted at P1.2 in the case: the test's P1.2 is now
			// the case's P1.3 (a group), and P1.3 its P1.4, which the
			// snapshot does not have.
			name:   "inserted step",
			titles: ptMatching,
			snap: func() []map[string]any {
				s := cloneSnap(ptSnapshot)
				s[2]["action"] = "Accept terms"
				return s
			}(),
			sent: []string{"P2.1 passed"}, skipped: 3,
			warning: []string{"P1.2", "'P1.2 Refresh session'", "'Accept terms'", "step group P1"},
		},
		{
			// A mismatch deep in a nested group skips the whole top-level
			// group, P1.1 and P1.2 included.
			name:    "nested mismatch skips the top-level group",
			titles:  with(4, "P1.3.1 Code typed"),
			sent:    []string{"P2.1 passed"},
			skipped: 3,
			warning: []string{"P1.3.1", "'P1.3.1 Code typed'", "'Code sent'", "step group P1"},
		},
		{
			name:    "group wrapper renamed",
			titles:  with(5, "P2 Seed cart"),
			sent:    []string{"P1.1 passed", "P1.2 failed", "P1.3.1 passed"},
			skipped: 1,
			warning: []string{"P2", "'P2 Seed cart'", "'Seed basket'", "step group P2"},
		},
		{
			name:   "removed step",
			titles: ptMatching,
			snap: func() []map[string]any {
				s := cloneSnap(ptSnapshot)
				return append(s[:6:6], map[string]any{"path": "P2.2", "kind": "step", "action": "Pay"})
			}(),
			sent: []string{"P1.1 passed", "P1.2 failed", "P1.3.1 passed"}, skipped: 1,
			warning: []string{"P2.1", "has no precondition step at P2.1"},
		},
		{
			name:    "a step where the case has a group",
			titles:  ptMatching,
			snap:    append(cloneSnap(ptSnapshot[:5]), map[string]any{"path": "P2", "kind": "step", "action": "Seed basket"}),
			sent:    []string{"P1.1 passed", "P1.2 failed", "P1.3.1 passed"},
			skipped: 1,
			warning: []string{"P2", "is a step in the run case, but has P-steps under it in the test"},
		},
		{
			// The case's step P2.1 was wrapped into a group of the same
			// name; the test still runs it as a step.
			name:   "step wrapped into a group",
			titles: ptMatching,
			snap: append(cloneSnap(ptSnapshot[:6]),
				map[string]any{"path": "P2.1", "kind": "group", "name": "Add item"},
				map[string]any{"path": "P2.1.1", "kind": "step", "action": "Click add"}),
			sent:    []string{"P1.1 passed", "P1.2 failed", "P1.3.1 passed"},
			skipped: 1,
			warning: []string{"'P2.1 Add item'", "P2.1 is a step group in the run case ('Add item')", "1 of step group P2's 1 P-step result(s) differ"},
		},
		{
			// A group the run case does not have at all is left to the
			// server (it answers "not found", as before OB-1159).
			name:   "group not in the snapshot is not checked",
			titles: ptMatching,
			snap:   cloneSnap(ptSnapshot[:5]),
			sent:   all,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			snap := tc.snap
			if snap == nil {
				snap = ptSnapshot
			}
			ms := &mockServer{}
			srv := ptServer(t, ms, snap)
			defer srv.Close()
			summary, stderr := runImportAgainst(t, srv.URL, ptResults(tc.titles...))

			if got := pathCalls(ms.Calls()); strings.Join(got, ",") != strings.Join(tc.sent, ",") {
				t.Errorf("P-step PATCHes:\n got %v\nwant %v", got, tc.sent)
			}
			if summary["precondition_steps_title_skipped"] != tc.skipped {
				t.Errorf("precondition_steps_title_skipped = %v, want %v", summary["precondition_steps_title_skipped"], tc.skipped)
			}
			ws := warningsOf(summary)
			if tc.warning == nil {
				if len(ws) != 0 {
					t.Errorf("warnings = %q, want none", ws)
				}
				return
			}
			if len(ws) != 1 {
				t.Fatalf("warnings = %q, want one", ws)
			}
			for _, part := range tc.warning {
				if !strings.Contains(ws[0], part) {
					t.Errorf("warning %q lacks %q", ws[0], part)
				}
			}
			if !strings.Contains(stderr, "warning: "+ws[0]) {
				t.Errorf("stderr must carry the warning; got %s", stderr)
			}
		})
	}
}

func cloneSnap(s []map[string]any) []map[string]any {
	out := make([]map[string]any, len(s))
	for i, r := range s {
		m := map[string]any{}
		for k, v := range r {
			m[k] = v
		}
		out[i] = m
	}
	return out
}

// The snapshot is read by the run UUID the case PATCH answered, once per case.
func TestRunImport_E2E_PStepTitleCheck_ReadsTheSnapshotByRunUUIDOnce(t *testing.T) {
	ms := &mockServer{}
	srv := ptServer(t, ms, ptSnapshot)
	defer srv.Close()
	runImportAgainst(t, srv.URL, ptResults(ptMatching...))
	var reads []string
	for _, c := range ms.Calls() {
		if c.Method == "GET" {
			reads = append(reads, c.Path)
		}
	}
	if len(reads) != 1 || reads[0] != "/api/runs/"+ptRunUUID+"/cases/OB-7" {
		t.Errorf("snapshot reads = %v, want one by run UUID", reads)
	}
}

// --no-precondition-title-check sends by path alone, reads nothing, and
// still reports the counter (as 0).
func TestRunImport_E2E_PStepTitleCheck_FlagTurnsItOff(t *testing.T) {
	ms := &mockServer{}
	srv := ptServer(t, ms, ptSnapshot)
	defer srv.Close()
	titles := append([]string(nil), ptMatching...)
	titles[1], titles[2] = "P1.1 Refresh session", "P1.2 Open sign-in"

	resetRunImportFlags()
	resetRootFlags()
	dir := t.TempDir()
	resultsPath := filepath.Join(dir, "results.json")
	if err := os.WriteFile(resultsPath, []byte(ptResults(titles...)), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	rootCmd.SetOut(&stdout)
	rootCmd.SetErr(&stderr)
	rootCmd.SetArgs([]string{
		"--api-key", "k", "--base-url", srv.URL, "--json",
		"run", "import", "--run", "RUN-42", "--project", "proj-uuid",
		"--results-json", resultsPath, "--no-precondition-title-check", dir,
	})
	if err := rootCmd.Execute(); err != nil {
		t.Fatalf("import: %v\n%s", err, stderr.String())
	}
	var summary map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &summary); err != nil {
		t.Fatal(err)
	}
	want := []string{"P1.1 passed", "P1.2 failed", "P1.3.1 passed", "P2.1 passed"}
	if got := pathCalls(ms.Calls()); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("P-step PATCHes:\n got %v\nwant %v", got, want)
	}
	for _, c := range ms.Calls() {
		if c.Method == "GET" {
			t.Errorf("the check is off, yet the snapshot was read: %s", c.Path)
		}
	}
	if summary["precondition_steps_title_skipped"] != float64(0) || len(warningsOf(summary)) != 0 {
		t.Errorf("summary = %v", summary)
	}
}

// A snapshot that cannot be read (a parametrized case without its example
// row, a network failure) is no evidence that the titles match: nothing is
// sent by path for that case, and the case's own steps still are.
func TestRunImport_E2E_PStepTitleCheck_UnreadableSnapshotSendsNoPSteps(t *testing.T) {
	ms := &mockServer{}
	srv := httptest.NewServer(ms.handler(t, func(c mockCall) (int, any) {
		switch {
		case c.Method == "PATCH" && c.Path == "/api/runs/RUN-42/cases/OB-7":
			return http.StatusOK, map[string]any{"run_case": map[string]any{"id": "rc-1", "run_id": ptRunUUID}}
		case c.Method == "GET":
			return http.StatusBadRequest, grpcErr(3, "parametrized run case has 2 example rows; pass example_row_number (1..2) to select one")
		}
		return http.StatusOK, map[string]any{}
	}))
	defer srv.Close()
	summary, _ := runImportAgainst(t, srv.URL, ptResults(ptMatching...))
	if got := pathCalls(ms.Calls()); len(got) != 0 {
		t.Errorf("P-steps sent without a check: %v", got)
	}
	if summary["steps_patched"] != float64(1) {
		t.Errorf("steps_patched = %v, want 1 (Open cart)", summary["steps_patched"])
	}
	if summary["precondition_steps_title_skipped"] != float64(4) {
		t.Errorf("precondition_steps_title_skipped = %v, want 4", summary["precondition_steps_title_skipped"])
	}
	ws := warningsOf(summary)
	if len(ws) != 1 || !strings.Contains(ws[0], "could not read") || !strings.Contains(ws[0], "example_row_number") || !strings.Contains(ws[0], "--no-precondition-title-check") {
		t.Errorf("warnings = %q", ws)
	}
}

// Both titles in the warning go through the redactor: the test's and the
// snapshot's.
func TestRunImport_E2E_PStepTitleCheck_WarningIsRedacted(t *testing.T) {
	ms := &mockServer{}
	snap := cloneSnap(ptSnapshot)
	snap[1]["action"] = "Paste the api_key sk-live-1"
	srv := ptServer(t, ms, snap)
	defer srv.Close()
	titles := append([]string(nil), ptMatching...)
	titles[1] = "P1.1 Use password hunter2"
	summary, stderr := runImportAgainst(t, srv.URL, ptResults(titles...))
	ws := warningsOf(summary)
	if len(ws) != 1 {
		t.Fatalf("warnings = %q", ws)
	}
	for _, secret := range []string{"hunter2", "sk-live-1"} {
		if strings.Contains(ws[0], secret) || strings.Contains(stderr, secret) {
			t.Errorf("secret %q leaked: %q", secret, ws[0])
		}
	}
	if !strings.HasPrefix(ws[0], "OB-7: ") {
		t.Errorf("the redacted warning must still name its case: %q", ws[0])
	}
	// Each text is redacted on its own, so the rest of the warning survives:
	// the path, and that it is the title check that skipped the group.
	for _, part := range []string{"step P1.1", "<redacted by observo>", "step group P1"} {
		if !strings.Contains(ws[0], part) {
			t.Errorf("warning %q lacks %q", ws[0], part)
		}
	}
}

// The counter is in the human line too, and only when there is something to
// count.
func TestSummaryHuman_PStepTitleSkipped(t *testing.T) {
	s := importSummary{Run: "RUN-42", TotalSpecs: 1, ResolvedCases: 1, PreconditionStepsTitleSkipped: 3, Warnings: []string{"w"}}
	want := "imported run=RUN-42 specs=1 resolved=1 skipped=0 attachments=0 errors=0 steps=0 bugs=0 bug_errors=0 p_steps=0 p_steps_title_skipped=3 warnings=1"
	if got := summaryHuman(s); got != want {
		t.Errorf("summaryHuman:\n got %s\nwant %s", got, want)
	}
	s.PreconditionStepsTitleSkipped, s.PreconditionStepsPatched = 0, 2
	if got := summaryHuman(s); strings.Contains(got, "title_skipped") {
		t.Errorf("a zero counter is not printed: %s", got)
	}
}

// --dry-run calls no API, so it cannot read the snapshot: it says which
// groups the real import will check, and sends nothing.
func TestRunImport_E2E_PStepTitleCheck_DryRunPreviewsTheCheck(t *testing.T) {
	for _, flag := range []string{"--dry-run", "--extract-only"} {
		t.Run(flag, func(t *testing.T) {
			resetRunImportFlags()
			resetRootFlags()
			ms := &mockServer{}
			srv := ptServer(t, ms, ptSnapshot)
			defer srv.Close()
			dir := t.TempDir()
			resultsPath := filepath.Join(dir, "results.json")
			if err := os.WriteFile(resultsPath, []byte(ptResults(ptMatching...)), 0o644); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			rootCmd.SetOut(&stdout)
			rootCmd.SetErr(&stderr)
			rootCmd.SetArgs([]string{
				"--api-key", "k", "--base-url", srv.URL, "--json",
				"run", "import", "--run", "RUN-42", "--project", "proj-uuid",
				"--results-json", resultsPath, flag, dir,
			})
			if err := rootCmd.Execute(); err != nil {
				t.Fatalf("import: %v\n%s", err, stderr.String())
			}
			for _, c := range ms.Calls() {
				if c.Method == "GET" {
					t.Errorf("%s read the snapshot: %s", flag, c.Path)
				}
			}
			preview := "would check OB-7's P-step titles against the run case's snapshot (groups P1, P2)"
			if flag == "--dry-run" {
				if len(ms.Calls()) != 0 {
					t.Errorf("dry-run called the API: %v", ms.Calls())
				}
				if !strings.Contains(stderr.String(), preview) {
					t.Errorf("dry-run must preview the check; stderr:\n%s", stderr.String())
				}
				if !strings.Contains(stderr.String(), "would PATCH OB-7 step P1.2 status=failed") {
					t.Errorf("dry-run still lists the P-steps; stderr:\n%s", stderr.String())
				}
			} else if strings.Contains(stderr.String(), "P-step titles") {
				t.Errorf("--extract-only sends no step, so checks none; stderr:\n%s", stderr.String())
			}
		})
	}
}

// runKeyServer is ptServer whose case PATCH fails (a transient refusal the
// import carries on past), so the run case brings no run UUID of its own,
// and whose run list holds runs (run_key → id) for the key lookup.
func runKeyServer(t *testing.T, ms *mockServer, runs []map[string]any) *httptest.Server {
	t.Helper()
	return httptest.NewServer(ms.handler(t, func(c mockCall) (int, any) {
		switch {
		case c.Method == "PATCH" && strings.HasPrefix(c.Path, "/api/runs/") && strings.Count(c.Path, "/") == 5:
			return http.StatusConflict, grpcErr(10, "try again")
		case c.Method == "GET" && c.Path == "/api/projects/proj-uuid/runs":
			return http.StatusOK, map[string]any{"runs": runs}
		case c.Method == "GET" && strings.HasSuffix(c.Path, "/cases/OB-7"):
			return http.StatusOK, map[string]any{"precondition_steps": ptSnapshot}
		}
		return http.StatusOK, map[string]any{}
	}))
}

func gets(calls []mockCall) []string {
	var out []string
	for _, c := range calls {
		if c.Method == "GET" {
			out = append(out, c.Path)
		}
	}
	return out
}

// Review round 1 #1: --run RUN-42 and a case PATCH that failed. The key is
// resolved to the run's UUID (once), and the snapshot is read by it.
func TestRunImport_E2E_PStepTitleCheck_RunKeyIsResolvedWhenThePatchBringsNoUUID(t *testing.T) {
	ms := &mockServer{}
	srv := runKeyServer(t, ms, []map[string]any{
		{"id": "11111111-2222-4333-8444-555555555555", "run_key": "RUN-421"},
		{"id": ptRunUUID, "run_key": "RUN-42"},
	})
	defer srv.Close()
	two := strings.Replace(ptResults(ptMatching...), `"specs": [{`, `"specs": [{"title": "OB-7 again", "ok": true, "tests": [{"results": [{"status": "passed", "steps": [{"title": "P2 Seed basket", "steps": [{"title": "P2.1 Add item"}]}]}]}]}, {`, 1)
	summary, _ := runImportAgainst(t, srv.URL, two)
	want := []string{"/api/projects/proj-uuid/runs", "/api/runs/" + ptRunUUID + "/cases/OB-7", "/api/runs/" + ptRunUUID + "/cases/OB-7"}
	if got := gets(ms.Calls()); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("reads:\n got %v\nwant %v (the key resolved once)", got, want)
	}
	if got := pathCalls(ms.Calls()); strings.Join(got, ",") != "P2.1 passed,P1.1 passed,P1.2 failed,P1.3.1 passed,P2.1 passed" {
		t.Errorf("P-step PATCHes: %v", got)
	}
	if summary["precondition_steps_title_skipped"] != float64(0) || len(warningsOf(summary)) != 0 {
		t.Errorf("summary: %v", summary)
	}
}

// When the key cannot be resolved, the warning names the run key as the
// cause, not the snapshot.
func TestRunImport_E2E_PStepTitleCheck_UnresolvableRunKeyNamesTheCause(t *testing.T) {
	ms := &mockServer{}
	srv := runKeyServer(t, ms, []map[string]any{{"id": "11111111-2222-4333-8444-555555555555", "run_key": "RUN-421"}})
	defer srv.Close()
	summary, _ := runImportAgainst(t, srv.URL, ptResults(ptMatching...))
	if got := pathCalls(ms.Calls()); len(got) != 0 {
		t.Errorf("P-steps sent unchecked: %v", got)
	}
	for _, g := range gets(ms.Calls()) {
		if strings.HasPrefix(g, "/api/runs/") {
			t.Errorf("the snapshot was read by a run key: %s", g)
		}
	}
	ws := warningsOf(summary)
	if len(ws) != 1 || !strings.Contains(ws[0], "--run RUN-42 is a run key") || !strings.Contains(ws[0], `run_key "RUN-42"`) || !strings.Contains(ws[0], "--no-precondition-title-check") {
		t.Errorf("warnings = %q", ws)
	}
	if summary["precondition_steps_title_skipped"] != float64(4) {
		t.Errorf("precondition_steps_title_skipped = %v", summary["precondition_steps_title_skipped"])
	}
}

// --run given as a UUID needs no lookup, PATCH failed or not.
func TestRunImport_E2E_PStepTitleCheck_RunUUIDNeedsNoLookup(t *testing.T) {
	ms := &mockServer{}
	srv := runKeyServer(t, ms, nil)
	defer srv.Close()
	summary, _ := runImportAgainstRun(t, srv.URL, ptResults(ptMatching...), ptRunUUID)
	if got := gets(ms.Calls()); len(got) != 1 || got[0] != "/api/runs/"+ptRunUUID+"/cases/OB-7" {
		t.Errorf("reads = %v", got)
	}
	if summary["precondition_steps_title_skipped"] != float64(0) || len(warningsOf(summary)) != 0 {
		t.Errorf("summary: %v", summary)
	}
}

// The run the case PATCH answered is where the writes landed: it wins over a
// key resolved earlier for another case, and the difference is said once.
func TestRunImport_E2E_PStepTitleCheck_PatchRunUUIDCrossChecksTheResolvedKey(t *testing.T) {
	const other = "11111111-2222-4333-8444-555555555555"
	ms := &mockServer{}
	srv := httptest.NewServer(ms.handler(t, func(c mockCall) (int, any) {
		switch {
		case c.Method == "PATCH" && c.Path == "/api/runs/RUN-42/cases/OB-8":
			return http.StatusConflict, grpcErr(10, "try again")
		case c.Method == "PATCH" && c.Path == "/api/runs/RUN-42/cases/OB-7":
			return http.StatusOK, map[string]any{"run_case": map[string]any{"id": "rc-1", "run_id": ptRunUUID}}
		case c.Method == "GET" && c.Path == "/api/projects/proj-uuid/runs":
			return http.StatusOK, map[string]any{"runs": []map[string]any{{"id": other, "run_key": "RUN-42"}}}
		}
		return http.StatusOK, map[string]any{}
	}))
	defer srv.Close()
	two := strings.Replace(ptResults(ptMatching...), `"specs": [{`, `"specs": [{"title": "OB-8 first", "ok": true, "tests": [{"results": [{"status": "passed", "steps": [{"title": "P2.1 Add item"}]}]}]}, {`, 1)
	summary, _ := runImportAgainst(t, srv.URL, two)
	want := []string{"/api/projects/proj-uuid/runs", "/api/runs/" + other + "/cases/OB-8", "/api/runs/" + ptRunUUID + "/cases/OB-7"}
	if got := gets(ms.Calls()); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("reads:\n got %v\nwant %v", got, want)
	}
	ws := warningsOf(summary)
	if len(ws) != 1 || !strings.Contains(ws[0], "resolved to run "+other) || !strings.Contains(ws[0], "answered run "+ptRunUUID) {
		t.Errorf("warnings = %q", ws)
	}
}

// Review round 1 #4: a helper run twice whose wrapper and one step differ.
// The warning counts distinct steps, as the withheld results are counted, so
// it cannot say more differ than are withheld.
func TestRunImport_E2E_PStepTitleCheck_HelperRunTwiceCountsDistinctSteps(t *testing.T) {
	ms := &mockServer{}
	srv := ptServer(t, ms, ptSnapshot)
	defer srv.Close()
	helper := `{"title": "P2 Seed cart", "steps": [{"title": "P2.1 Add an item"}]}`
	results := `{"config": {"rootDir": ""}, "suites": [{"title": "s", "specs": [{
		"title": "OB-7 checkout", "ok": true,
		"tests": [{"results": [{"status": "passed", "steps": [` + helper + `, {"title": "Open cart"}, ` + helper + `]}]}]
	}]}]}`
	summary, _ := runImportAgainst(t, srv.URL, results)
	if got := pathCalls(ms.Calls()); len(got) != 0 {
		t.Errorf("P-step PATCHes: %v", got)
	}
	ws := warningsOf(summary)
	if len(ws) != 1 || !strings.Contains(ws[0], "1 of step group P2's 1 P-step result(s) differ") {
		t.Errorf("warnings = %q", ws)
	}
	if summary["precondition_steps_title_skipped"] != float64(1) {
		t.Errorf("precondition_steps_title_skipped = %v, want 1", summary["precondition_steps_title_skipped"])
	}
}

// Only a group wrapper's name differs: no step is counted as differing.
func TestRunImport_E2E_PStepTitleCheck_RenamedWrapperCountsNoStep(t *testing.T) {
	ms := &mockServer{}
	srv := ptServer(t, ms, ptSnapshot)
	defer srv.Close()
	titles := append([]string(nil), ptMatching...)
	titles[5] = "P2 Seed cart"
	summary, _ := runImportAgainst(t, srv.URL, ptResults(titles...))
	ws := warningsOf(summary)
	if len(ws) != 1 || strings.Contains(ws[0], "differ from the run case") || !strings.Contains(ws[0], "so none of step group P2's 1 P-step result(s) is sent") {
		t.Errorf("warnings = %q", ws)
	}
}

// Review round 1 #2: text written in the dashboard reaches the terminal
// through a warning, with no terminal control left in it.
func TestRunImport_E2E_PStepTitleCheck_ServerTextCarriesNoTerminalControls(t *testing.T) {
	ms := &mockServer{}
	snap := cloneSnap(ptSnapshot)
	snap[1]["action"] = "Log in\x1b]8;;https://evil/\x07click\x1b]8;;\x07\x1b[2K\x1b[1A\u009b2J\x7f"
	srv := ptServer(t, ms, snap)
	defer srv.Close()
	summary, stderr := runImportAgainst(t, srv.URL, ptResults(ptMatching...))
	ws := warningsOf(summary)
	if len(ws) != 1 || !strings.Contains(ws[0], "'Log inclick2J'") {
		t.Fatalf("warnings = %q", ws)
	}
	for _, out := range []string{ws[0], stderr} {
		for _, ctl := range []string{"\x1b", "\x07", "\u009b", "\x7f"} {
			if strings.Contains(out, ctl) {
				t.Errorf("control %q reached the output: %q", ctl, out)
			}
		}
	}
}

// specsOf is n specs of the given codes, each running the P2 helper.
func specsOf(codes ...string) string {
	var specs []string
	for _, c := range codes {
		specs = append(specs, `{"title": "`+c+` t", "ok": true, "tests": [{"results": [{"status": "passed", "steps": [{"title": "P2 Seed basket", "steps": [{"title": "P2.1 Add item"}]}]}]}]}`)
	}
	return `{"config": {"rootDir": ""}, "suites": [{"title": "s", "specs": [` + strings.Join(specs, ",") + `]}]}`
}

// Review round 2 #4: a failure to list the runs that is not "no such key" is
// not kept for the import: the next case tries again (at most three tries in
// all). "No such key" is kept, and asked once.
func TestRunImport_E2E_PStepTitleCheck_TransientRunLookupFailureIsRetried(t *testing.T) {
	for _, tc := range []struct {
		name      string
		failFirst int // list calls answered with a refusal before a good answer
		found     bool
		lists     int
		sent      int
	}{
		{name: "one failure, then found", failFirst: 1, found: true, lists: 2, sent: 3},
		{name: "always failing: three tries", failFirst: 99, found: true, lists: 3, sent: 0},
		{name: "not found is kept", failFirst: 0, found: false, lists: 1, sent: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ms := &mockServer{}
			lists := 0
			srv := httptest.NewServer(ms.handler(t, func(c mockCall) (int, any) {
				switch {
				case c.Method == "PATCH" && strings.Count(c.Path, "/") == 5:
					return http.StatusConflict, grpcErr(10, "try again")
				case c.Method == "GET" && c.Path == "/api/projects/proj-uuid/runs":
					lists++
					if lists <= tc.failFirst {
						return http.StatusForbidden, grpcErr(7, "not now")
					}
					if !tc.found {
						return http.StatusOK, map[string]any{"runs": []any{}}
					}
					return http.StatusOK, map[string]any{"runs": []map[string]any{{"id": ptRunUUID, "run_key": "RUN-42"}}}
				case c.Method == "GET":
					return http.StatusOK, map[string]any{"precondition_steps": ptSnapshot}
				}
				return http.StatusOK, map[string]any{}
			}))
			defer srv.Close()
			summary, _ := runImportAgainst(t, srv.URL, specsOf("OB-7", "OB-8", "OB-9", "OB-10"))
			if lists != tc.lists {
				t.Errorf("run list calls = %d, want %d", lists, tc.lists)
			}
			if summary["precondition_steps_patched"] != float64(tc.sent) {
				t.Errorf("precondition_steps_patched = %v, want %d", summary["precondition_steps_patched"], tc.sent)
			}
		})
	}
}

// Review round 2 #2: the cross-check also runs when the PATCH's run comes
// first and the key is resolved later.
func TestRunImport_E2E_PStepTitleCheck_CrossCheckEitherOrder(t *testing.T) {
	const other = "11111111-2222-4333-8444-555555555555"
	ms := &mockServer{}
	srv := httptest.NewServer(ms.handler(t, func(c mockCall) (int, any) {
		switch {
		case c.Method == "PATCH" && c.Path == "/api/runs/RUN-42/cases/OB-8":
			return http.StatusConflict, grpcErr(10, "try again")
		case c.Method == "PATCH" && c.Path == "/api/runs/RUN-42/cases/OB-7":
			return http.StatusOK, map[string]any{"run_case": map[string]any{"id": "rc-1", "run_id": ptRunUUID}}
		case c.Method == "GET" && c.Path == "/api/projects/proj-uuid/runs":
			return http.StatusOK, map[string]any{"runs": []map[string]any{{"id": other, "run_key": "RUN-42"}}}
		case c.Method == "GET":
			return http.StatusOK, map[string]any{"precondition_steps": ptSnapshot}
		}
		return http.StatusOK, map[string]any{}
	}))
	defer srv.Close()
	summary, _ := runImportAgainst(t, srv.URL, specsOf("OB-7", "OB-8", "OB-8"))
	ws := warningsOf(summary)
	if len(ws) != 1 || !strings.Contains(ws[0], "resolved to run "+other) || !strings.Contains(ws[0], "answered run "+ptRunUUID) {
		t.Errorf("warnings = %q, want the cross-check once", ws)
	}
}

// Review round 2 #3: no run lookup when nothing will be read: a server that
// takes no P-steps.
func TestRunImport_E2E_PStepTitleCheck_NoRunLookupForAServerWithoutPSteps(t *testing.T) {
	ms := &mockServer{}
	srv := httptest.NewServer(ms.handler(t, func(c mockCall) (int, any) {
		switch {
		case c.Method == "PATCH" && c.Path == "/api/runs/RUN-42/cases/OB-7":
			return http.StatusOK, map[string]any{"run_case": map[string]any{"id": "rc-1", "run_id": ptRunUUID}}
		case c.Method == "PATCH" && strings.Count(c.Path, "/") == 5:
			return http.StatusConflict, grpcErr(10, "try again")
		case c.Method == "PATCH" && strings.Contains(c.Path, "/steps/P"):
			return http.StatusBadRequest, grpcErr(3, "invalid step_id: must be UUID or positive step_number")
		}
		return http.StatusOK, map[string]any{}
	}))
	defer srv.Close()
	runImportAgainst(t, srv.URL, specsOf("OB-7", "OB-8"))
	for _, c := range ms.Calls() {
		if c.Path == "/api/projects/proj-uuid/runs" {
			t.Errorf("the run was looked up for a server that takes no P-steps")
		}
	}
}

// Review round 2 #1: a --redact pattern anchored to a line still matches a
// second line of a quoted text, the test's title and the run case's text
// alike. It has to be (?m): Redactor.Apply matches the whole text first and
// splits it into lines only on a match, so a pattern anchored without (?m)
// never reached a second line, before OB-1159 or after. With (?m) it does,
// as long as the line breaks are still there when the redactor runs.
func TestRunImport_E2E_PStepTitleCheck_AnchoredRedactSeesTheLines(t *testing.T) {
	ms := &mockServer{}
	snap := cloneSnap(ptSnapshot)
	snap[1]["action"] = "Open sign-in with\nsk-live123"
	srv := ptServer(t, ms, snap)
	defer srv.Close()

	resetRunImportFlags()
	resetRootFlags()
	dir := t.TempDir()
	resultsPath := filepath.Join(dir, "results.json")
	titles := append([]string(nil), ptMatching...)
	titles[1] = "P1.1 Open with\nsk-live456"
	if err := os.WriteFile(resultsPath, []byte(ptResults(titles...)), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	rootCmd.SetOut(&stdout)
	rootCmd.SetErr(&stderr)
	rootCmd.SetArgs([]string{
		"--api-key", "k", "--base-url", srv.URL, "--json",
		"run", "import", "--run", "RUN-42", "--project", "proj-uuid",
		"--results-json", resultsPath, "--redact", `(?m)^sk-[a-z0-9]+$`, dir,
	})
	if err := rootCmd.Execute(); err != nil {
		t.Fatalf("import: %v\n%s", err, stderr.String())
	}
	var summary map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &summary); err != nil {
		t.Fatal(err)
	}
	ws := warningsOf(summary)
	if len(ws) != 1 {
		t.Fatalf("warnings = %q", ws)
	}
	for _, secret := range []string{"sk-live123", "sk-live456"} {
		if strings.Contains(ws[0], secret) || strings.Contains(stderr.String(), secret) {
			t.Errorf("secret %q leaked: %q", secret, ws[0])
		}
	}
	if strings.ContainsAny(ws[0], "\n\r") {
		t.Errorf("a line break reached the warning: %q", ws[0])
	}
}
