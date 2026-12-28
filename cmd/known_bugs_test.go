package cmd

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
)

// knownBugServer models the two endpoints a push with known bugs reaches: the
// run-case PATCH, which answers with the run case it wrote, and LinkJiraIssue,
// which — like the server since OB-1162 — records a (run case, key) once and
// answers already_linked after that.
type knownBugServer struct {
	mu      sync.Mutex
	linked  map[string]bool // run_case_id|KEY
	links   []map[string]any
	linkErr int // non-zero: every link answers this status
}

func (s *knownBugServer) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "PATCH" && strings.Contains(r.URL.Path, "/cases/"):
			code := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
			_ = json.NewEncoder(w).Encode(map[string]any{"run_case": map[string]any{"id": "rc-" + code}})
		case r.Method == "POST" && r.URL.Path == "/api/integrations/jira/issue/link":
			var b map[string]any
			_ = json.NewDecoder(r.Body).Decode(&b)
			s.links = append(s.links, b)
			if s.linkErr != 0 {
				w.WriteHeader(s.linkErr)
				_, _ = w.Write([]byte(`{"code":9,"message":"this project has no Jira integration"}`))
				return
			}
			key, _ := b["issue_key"].(string)
			if u, _ := b["issue_url"].(string); u != "" {
				key = strings.ToUpper(u[strings.LastIndex(u, "/")+1:])
			}
			id := b["run_case_id"].(string) + "|" + key
			already := s.linked[id]
			s.linked[id] = true
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "issue_key": key, "already_linked": already})
		default:
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, 500)
		}
	})
}

// attached lists what each call named, as "run_case_id key-or-url".
func (s *knownBugServer) attached() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, b := range s.links {
		name, _ := b["issue_key"].(string)
		if u, _ := b["issue_url"].(string); u != "" {
			name = u
		}
		out = append(out, b["run_case_id"].(string)+" "+name)
	}
	sort.Strings(out)
	return out
}

func pushKnownBugs(t *testing.T, url string, extra ...string) string {
	t.Helper()
	resetPushFlags()
	args := append([]string{"jvm", "push", "--from", "testdata/known-bugs-allure", "--run", "RUN-1",
		"--api-key", "k", "--base-url", url}, extra...)
	out, err := executeRoot(t, args...)
	if err != nil {
		t.Fatalf("push: %v\n%s", err, out)
	}
	return out
}

// The acceptance of OB-1163 on a real allure-results fixture: a failed test's
// @Issue, a skipped test's @Link and a broken test's bare key reach their run
// cases; the passed test's identical @Issue does not; a docs link, a GitHub
// issue and the tms join are never sent; and a second push of the same run
// attaches nothing new.
func TestJVMPush_AttachesKnownBugsToFailedAndSkippedOnly(t *testing.T) {
	s := &knownBugServer{linked: map[string]bool{}}
	srv := httptest.NewServer(s.handler())
	defer srv.Close()

	out := pushKnownBugs(t, srv.URL, "--project", "PD")

	want := []string{
		"rc-PD-201 https://acme.atlassian.net/browse/PD-742",
		"rc-PD-202 https://acme.atlassian.net/browse/pd-750",
		"rc-PD-204 PD-9",
	}
	if got := s.attached(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("attached:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, b := range s.links {
		if b["project_id"] != "PD" {
			t.Errorf("link sent without the project: %v", b)
		}
	}
	if !strings.Contains(out, "bugs=3 ") {
		t.Errorf("summary should count 3 attached: %s", out)
	}

	out = pushKnownBugs(t, srv.URL, "--project", "PD")
	if !strings.Contains(out, "bugs=0 ") || !strings.Contains(out, "errors=0") {
		t.Errorf("a re-push must attach nothing new and fail nothing: %s", out)
	}
	if len(s.linked) != 3 {
		t.Errorf("a re-push must not name a fourth attachment: %v", s.linked)
	}
}

// A refusal — here the project has no Jira integration — warns and counts; the
// statuses are still written and the push exits 0.
func TestJVMPush_AKnownBugRefusalDoesNotFailThePush(t *testing.T) {
	s := &knownBugServer{linked: map[string]bool{}, linkErr: http.StatusBadRequest}
	srv := httptest.NewServer(s.handler())
	defer srv.Close()

	out := pushKnownBugs(t, srv.URL, "--project", "PD")

	if !strings.Contains(out, "updated=4") || !strings.Contains(out, "bugs=0 ") || !strings.Contains(out, "errors=3") {
		t.Errorf("statuses must land and each refusal count once: %s", out)
	}
	if !strings.Contains(out, "warn: attach known bug PD-742 to PD-201") {
		t.Errorf("a refusal must name the bug and the case: %s", out)
	}
}

// Attaching needs a project; a status-only push (--manifest, no --project) is
// still allowed, so it warns once and attaches nothing.
func TestJVMPush_KnownBugsWithoutAProjectWarnOnce(t *testing.T) {
	s := &knownBugServer{linked: map[string]bool{}}
	srv := httptest.NewServer(s.handler())
	defer srv.Close()

	mf := filepath.Join(t.TempDir(), "m.json")
	if err := os.WriteFile(mf, []byte(`{"version":1,"entries":[
		{"code":"PD-201","fq_name":"a.A#one","result":{"status":"FAIL"},"references":[{"kind":"ticket","value":"PD-742"}]},
		{"code":"PD-202","fq_name":"a.A#two","result":{"status":"SKIP"},"references":[{"kind":"ticket","value":"PD-743"}]}
	]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	resetPushFlags()
	out, err := executeRoot(t, "jvm", "push", "--manifest", mf, "--run", "RUN-1", "--api-key", "k", "--base-url", srv.URL)
	if err != nil {
		t.Fatalf("push: %v\n%s", err, out)
	}
	if len(s.links) != 0 {
		t.Errorf("nothing may be attached without a project: %v", s.links)
	}
	if strings.Count(out, "known bugs not attached") != 1 {
		t.Errorf("want exactly one warning: %s", out)
	}
}

// A dry run names what it would attach and calls nothing.
func TestJVMPush_DryRunNamesKnownBugs(t *testing.T) {
	resetPushFlags()
	out, err := executeRoot(t, "jvm", "push", "--from", "testdata/known-bugs-allure", "--run", "RUN-1",
		"--project", "PD", "--dry-run")
	if err != nil {
		t.Fatalf("push: %v\n%s", err, out)
	}
	for _, want := range []string{"would attach known bug PD-742 to PD-201", "would attach known bug PD-750 to PD-202", "would attach known bug PD-9 to PD-204"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "to PD-203") {
		t.Errorf("a passed test has no known bug to attach:\n%s", out)
	}
}

// Playwright: `{ type: 'issue' }` annotations on a failed test reach its run
// case; the same annotation on a passed test does not; a GitHub issue is not a
// Jira issue and is not sent.
func TestRunImport_AttachesIssueAnnotationsToFailedOnly(t *testing.T) {
	resetRunImportFlags()
	resetRootFlags()
	s := &knownBugServer{linked: map[string]bool{}}
	srv := httptest.NewServer(s.handler())
	defer srv.Close()

	dir := t.TempDir()
	results := `{"suites":[{"title":"wallet.spec.ts","specs":[
	  {"title":"OB-1 deposit is credited","ok":false,"tests":[{"status":"unexpected",
	    "annotations":[{"type":"issue","description":"OB-742"},{"type":"issue","description":"https://github.com/acme/web/issues/3"}],
	    "results":[{"status":"failed","retry":0,
	      "annotations":[{"type":"issue","description":"https://acme.atlassian.net/browse/OB-750"}]}]}]},
	  {"title":"OB-2 wallet is created","ok":true,"tests":[{"status":"expected",
	    "annotations":[{"type":"issue","description":"OB-742"}],
	    "results":[{"status":"passed","retry":0}]}]}
	]}]}`
	resultsPath := filepath.Join(dir, "results.json")
	if err := os.WriteFile(resultsPath, []byte(results), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := executeRoot(t, "--api-key", "k", "--base-url", srv.URL,
		"run", "import", "--from", "playwright", "--run", "RUN-42", "--project", "OB",
		"--results-json", resultsPath, dir)
	if err != nil {
		t.Fatalf("import: %v\n%s", err, out)
	}
	want := []string{"rc-OB-1 OB-742", "rc-OB-1 https://acme.atlassian.net/browse/OB-750"}
	if got := s.attached(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("attached:\n%s\nwant:\n%s\nout:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"), out)
	}
	if !strings.Contains(out, "bugs=2") {
		t.Errorf("summary should count 2 attached: %s", out)
	}
}
