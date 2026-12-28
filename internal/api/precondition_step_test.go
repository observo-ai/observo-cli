package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestUpdateRunCasePreconditionStep_PatchesThePathRoute(t *testing.T) {
	var gotPath, gotMethod, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotMethod = r.URL.Path, r.Method
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c, _ := New(Options{BaseURL: srv.URL, APIKey: "k", Timeout: 2 * time.Second})
	err := c.UpdateRunCasePreconditionStep(context.Background(), UpdateRunCasePreconditionStepRequest{
		RunID: "r1", ShortCode: "OB-7", Path: "P1.2", Status: "failed", Comment: "token expired",
	})
	if err != nil {
		t.Fatalf("UpdateRunCasePreconditionStep: %v", err)
	}
	if gotMethod != "PATCH" || gotPath != "/api/runs/r1/cases/OB-7/steps/P1.2" {
		t.Errorf("method/path: %s %s", gotMethod, gotPath)
	}
	if gotBody != `{"status":"failed","comment":"token expired"}` {
		t.Errorf("body: %s", gotBody)
	}
}

func TestUpdateRunCasePreconditionStep_RejectsWhatIsNotAPath(t *testing.T) {
	c, _ := New(Options{BaseURL: "https://x", APIKey: "k"})
	for _, p := range []string{"", "1", "p1.2", "P0", "P1.", "P1.2 x", "P1/../2"} {
		err := c.UpdateRunCasePreconditionStep(context.Background(), UpdateRunCasePreconditionStepRequest{
			RunID: "r1", ShortCode: "OB-7", Path: p, Status: "passed",
		})
		if err == nil {
			t.Errorf("path %q: expected a validation error", p)
		}
	}
}

func TestClassifyPreconditionStepError(t *testing.T) {
	he := func(status int, body string) error {
		return &HTTPError{StatusCode: status, URL: "u", Body: body}
	}
	cases := []struct {
		name string
		err  error
		want PreconditionStepErrorKind
	}{
		{"unknown path", he(404, `{"code":5,"message":"precondition step not found in this run case","details":[]}`), PreconditionStepErrUnknownPath},
		{"group path", he(400, `{"code":9,"message":"P1 is a step group: its status is derived from its steps and cannot be set","details":[]}`), PreconditionStepErrGroupPath},
		{"old server", he(400, `{"code":3,"message":"invalid step_id: must be UUID or positive step_number","details":[]}`), PreconditionStepErrUnsupported},
		// NotFound, but for the run case: not an unknown path.
		{"run case not attached", he(404, `{"code":5,"message":"run case not found for this run and test case","details":[]}`), PreconditionStepErrOther},
		// InvalidArgument, but for the status: not an old server.
		{"bad status", he(400, `{"code":3,"message":"invalid status \"x\": must be passed, failed, skipped, blocked or not_started","details":[]}`), PreconditionStepErrOther},
		{"not json", he(502, `<html>bad gateway</html>`), PreconditionStepErrOther},
		{"network", errors.New("dial tcp: refused"), PreconditionStepErrOther},
	}
	for _, tc := range cases {
		if got := ClassifyPreconditionStepError(tc.err); got != tc.want {
			t.Errorf("%s: got %d want %d", tc.name, got, tc.want)
		}
	}
}
