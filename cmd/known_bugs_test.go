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
	mu        sync.Mutex
	linked    map[string]bool // run_case_id|KEY
	links     []map[string]any
	linkErr   int  // non-zero: every link answers this status
	noRunCase bool // the PATCH answers without the run case (an older server)
}

func (s *knownBugServer) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "PATCH" && strings.Contains(r.URL.Path, "/cases/"):
			code := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
			if s.noRunCase {
				_, _ = w.Write([]byte(`{}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"run_case": map[string]any{"id": "rc-" + code, "run_id": testRunUUID}})
		case r.Method == "GET" && strings.Contains(r.URL.Path, "/cases/"):
			// The run case read the P-step title check makes (OB-1159): a
			// case with no step groups, so there is nothing to check.
			code := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
			_ = json.NewEncoder(w).Encode(map[string]any{"run_case": map[string]any{"id": "rc-" + code, "run_id": testRunUUID}})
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
				// The project's site is acme; a URL on any other host is
				// refused, as the server does.
				if !strings.HasPrefix(strings.ToLower(u), "https://acme.atlassian.net/") {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"code":3,"message":"jira issue url does not belong to this project's Jira site"}`))
					return
				}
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
		// The broken test names PD-9 twice: bare (the project's site) and by
		// a URL. The client cannot tell they are one site, so it sends both
		// and the server answers the second already_linked.
		"rc-PD-204 https://acme.atlassian.net/browse/PD-9",
	}
	if got := s.attached(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("attached:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, b := range s.links {
		if b["project_id"] != "PD" {
			t.Errorf("link sent without the project: %v", b)
		}
	}
	if !strings.Contains(out, "bugs=3 ") || !strings.Contains(out, "bug_errors=0 ") {
		t.Errorf("summary should count 3 attached (the 4th call was already linked): %s", out)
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

	if !strings.Contains(out, "updated=4") || !strings.Contains(out, "bugs=0 ") ||
		!strings.Contains(out, "bug_errors=4 ") || !strings.Contains(out, " errors=0") {
		t.Errorf("statuses must land, each refusal count once, and apart from the push's own errors: %s", out)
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
	if !strings.Contains(out, "bugs=4 ") {
		t.Errorf("a dry run counts every attach it would send: %s", out)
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

// An older server answers the PATCH without the run case: the bugs cannot be
// addressed, so each case warns and counts, and nothing is sent.
func TestJVMPush_NoRunCaseInTheAnswerAttachesNothing(t *testing.T) {
	s := &knownBugServer{linked: map[string]bool{}, noRunCase: true}
	srv := httptest.NewServer(s.handler())
	defer srv.Close()

	out := pushKnownBugs(t, srv.URL, "--project", "PD")

	if len(s.links) != 0 {
		t.Errorf("nothing can be attached without a run case id: %v", s.links)
	}
	if !strings.Contains(out, "bug_errors=3 ") || strings.Count(out, "did not return the run case") != 3 {
		t.Errorf("each case with bugs must warn and count: %s", out)
	}
}

// Two jvm results with one code: the run case ends at the LAST status written,
// and a bug is shown only if that status is one a bug can explain.
func TestJVMPush_ABugFollowsTheStatusTheRunCaseEndsAt(t *testing.T) {
	s := &knownBugServer{linked: map[string]bool{}}
	srv := httptest.NewServer(s.handler())
	defer srv.Close()

	mf := filepath.Join(t.TempDir(), "m.json")
	if err := os.WriteFile(mf, []byte(`{"version":1,"entries":[
		{"code":"PD-301","fq_name":"a.A#x[1]","result":{"status":"FAIL"},"references":[{"kind":"ticket","value":"PD-742"}]},
		{"code":"PD-301","fq_name":"a.A#x[2]","result":{"status":"PASS"},"references":[{"kind":"ticket","value":"PD-742"}]},
		{"code":"PD-302","fq_name":"a.A#y[1]","result":{"status":"PASS"}},
		{"code":"PD-302","fq_name":"a.A#y[2]","result":{"status":"FAIL"},"references":[{"kind":"ticket","value":"PD-743"}]}
	]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	resetPushFlags()
	out, err := executeRoot(t, "jvm", "push", "--manifest", mf, "--run", "RUN-1", "--project", "PD",
		"--api-key", "k", "--base-url", srv.URL)
	if err != nil {
		t.Fatalf("push: %v\n%s", err, out)
	}
	if got := strings.Join(s.attached(), ","); got != "rc-PD-302 PD-743" {
		t.Errorf("attached %q; PD-301 ends passed and must get nothing", got)
	}
}

func writePlaywrightResults(t *testing.T, body string) (dir, path string) {
	t.Helper()
	dir = t.TempDir()
	path = filepath.Join(dir, "results.json")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir, path
}

// Two Playwright specs resolving one code (a test generated in a loop): the
// passing one is written last, so the run case shows passed and gets no bug.
// And on a multi-project spec only the failing project's annotations count.
func TestRunImport_ABugFollowsTheResultThatWasWritten(t *testing.T) {
	resetRunImportFlags()
	resetRootFlags()
	s := &knownBugServer{linked: map[string]bool{}}
	srv := httptest.NewServer(s.handler())
	defer srv.Close()

	dir, path := writePlaywrightResults(t, `{"suites":[{"title":"loop.spec.ts","specs":[
	  {"title":"OB-5 deposit usd","ok":false,"tests":[{"status":"unexpected",
	    "annotations":[{"type":"issue","description":"OB-742"}],
	    "results":[{"status":"failed","retry":0}]}]},
	  {"title":"OB-5 deposit eur","ok":true,"tests":[{"status":"expected",
	    "results":[{"status":"passed","retry":0}]}]},
	  {"title":"OB-6 checkout","ok":false,"tests":[
	    {"projectName":"chromium","status":"expected","annotations":[{"type":"issue","description":"OB-800"}],
	      "results":[{"status":"passed","retry":0}]},
	    {"projectName":"webkit","status":"unexpected","annotations":[{"type":"issue","description":"OB-801"}],
	      "results":[{"status":"failed","retry":0}]}]}
	]}]}`)
	out, err := executeRoot(t, "--api-key", "k", "--base-url", srv.URL,
		"run", "import", "--from", "playwright", "--run", "RUN-42", "--project", "OB",
		"--results-json", path, dir)
	if err != nil {
		t.Fatalf("import: %v\n%s", err, out)
	}
	if got := strings.Join(s.attached(), ","); got != "rc-OB-6 OB-801" {
		t.Errorf("attached %q; want only webkit's OB-801 on OB-6\n%s", got, out)
	}
}

// --extract-only writes no status, so it attaches nothing — and says so once.
func TestRunImport_ExtractOnlySaysItAttachesNoBugs(t *testing.T) {
	resetRunImportFlags()
	resetRootFlags()
	s := &knownBugServer{linked: map[string]bool{}}
	srv := httptest.NewServer(s.handler())
	defer srv.Close()

	dir, path := writePlaywrightResults(t, `{"suites":[{"title":"a.spec.ts","specs":[
	  {"title":"OB-1 a","ok":false,"tests":[{"status":"unexpected","annotations":[{"type":"issue","description":"OB-742"}],
	    "results":[{"status":"failed","retry":0}]}]},
	  {"title":"OB-2 b","ok":false,"tests":[{"status":"unexpected","annotations":[{"type":"issue","description":"OB-743"}],
	    "results":[{"status":"failed","retry":0}]}]}
	]}]}`)
	out, err := executeRoot(t, "--api-key", "k", "--base-url", srv.URL,
		"run", "import", "--from", "playwright", "--run", "RUN-42", "--project", "OB", "--extract-only",
		"--results-json", path, dir)
	if err != nil {
		t.Fatalf("import: %v\n%s", err, out)
	}
	if len(s.links) != 0 {
		t.Errorf("extract-only must attach nothing: %v", s.links)
	}
	if strings.Count(out, "--extract-only attaches no known bugs") != 1 {
		t.Errorf("want exactly one note:\n%s", out)
	}
}

// The run case keeps the last writer's bugs, not every writer's: a passing
// result's annotation is not the known cause of a later failure.
func TestRunImport_APassingResultsBugIsNotALaterFailuresCause(t *testing.T) {
	resetRunImportFlags()
	resetRootFlags()
	s := &knownBugServer{linked: map[string]bool{}}
	srv := httptest.NewServer(s.handler())
	defer srv.Close()

	dir, path := writePlaywrightResults(t, `{"suites":[{"title":"loop.spec.ts","specs":[
	  {"title":"OB-5 deposit usd","ok":true,"tests":[{"status":"expected",
	    "annotations":[{"type":"issue","description":"OB-742"}],
	    "results":[{"status":"passed","retry":0}]}]},
	  {"title":"OB-5 deposit eur","ok":false,"tests":[{"status":"unexpected",
	    "results":[{"status":"failed","retry":0}]}]}
	]}]}`)
	out, err := executeRoot(t, "--api-key", "k", "--base-url", srv.URL,
		"run", "import", "--from", "playwright", "--run", "RUN-42", "--project", "OB",
		"--results-json", path, dir)
	if err != nil {
		t.Fatalf("import: %v\n%s", err, out)
	}
	if len(s.links) != 0 {
		t.Errorf("OB-742 belonged to the passing result: %v", s.links)
	}
}

// A dry run of --extract-only previews what the real run does: no attach.
func TestRunImport_DryRunExtractOnlyPreviewsNoAttach(t *testing.T) {
	resetRunImportFlags()
	resetRootFlags()
	dir, path := writePlaywrightResults(t, `{"suites":[{"title":"a.spec.ts","specs":[
	  {"title":"OB-1 a","ok":false,"tests":[{"status":"unexpected","annotations":[{"type":"issue","description":"OB-742"}],
	    "results":[{"status":"failed","retry":0}]}]}
	]}]}`)
	out, err := executeRoot(t, "run", "import", "--from", "playwright", "--run", "RUN-42", "--project", "OB",
		"--extract-only", "--dry-run", "--results-json", path, dir)
	if err != nil {
		t.Fatalf("import: %v\n%s", err, out)
	}
	if strings.Contains(out, "would attach known bug") || !strings.Contains(out, "bugs=0 ") ||
		!strings.Contains(out, "--extract-only attaches no known bugs") {
		t.Errorf("dry-run extract-only must preview no attach:\n%s", out)
	}
}

// A ticket whose URL cannot be sent is named, not silently dropped.
func TestJVMPush_AnUnreadableTicketURLIsNamed(t *testing.T) {
	s := &knownBugServer{linked: map[string]bool{}}
	srv := httptest.NewServer(s.handler())
	defer srv.Close()

	mf := filepath.Join(t.TempDir(), "m.json")
	if err := os.WriteFile(mf, []byte(`{"version":1,"entries":[
		{"code":"PD-401","fq_name":"a.A#x","result":{"status":"FAIL"},"references":[{"kind":"ticket","value":"PD-742","url":"http://jira.corp/browse/PD-742"}]}
	]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	resetPushFlags()
	out, err := executeRoot(t, "jvm", "push", "--manifest", mf, "--run", "RUN-1", "--project", "PD",
		"--api-key", "k", "--base-url", srv.URL)
	if err != nil {
		t.Fatalf("push: %v\n%s", err, out)
	}
	if len(s.links) != 0 || !strings.Contains(out, "issue http://jira.corp/browse/PD-742 is not an https Jira issue URL") {
		t.Errorf("want nothing sent and the URL named:\n%s", out)
	}
}
