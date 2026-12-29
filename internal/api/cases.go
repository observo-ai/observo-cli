package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// CaseStatus is the closed set of allowed run-case statuses.
// `flaky` is NOT a valid PATCH input — the server represents flake at
// the layer-aggregate level (PipelineLayer.Flaky). Reporters mapping
// from Playwright should fold passed-on-retry into `passed` per the
// OB-304 convention.
var caseStatuses = map[string]struct{}{
	"passed":  {},
	"failed":  {},
	"skipped": {},
	"blocked": {}, // timedOut, interrupted, infra problems
}

// IsValidCaseStatus exposes the enum to subcommands so they can fail
// fast at the CLI boundary instead of after the API round-trip.
func IsValidCaseStatus(s string) bool {
	_, ok := caseStatuses[s]
	return ok
}

// BatchAddCases attaches one or more test cases (by short code) to a
// run.
//
// OB-600: the server's /cases:batch_add now accepts short codes via the
// dedicated `test_case_codes` field (resolved account+private-project
// scoped) and authorizes account-scoped API keys — so the CLI's API-key
// path works here now. (Previously it sent codes in `test_case_ids`,
// which the server validated as UUIDs and rejected, and the endpoint was
// PASETO/JWT-only — hence this was pulled out of EnsureAndUpdateRunCase.)
//
// Primary caller: `observo run case add`, used to PRE-ATTACH a plan-less
// run's cases up front (the Prove loop) so each later writeback finds its
// case already attached instead of 404-ing.
func (c *Client) BatchAddCases(ctx context.Context, runID string, shortCodes []string) error {
	if runID == "" {
		return errors.New("BatchAddCases: run_id required")
	}
	if len(shortCodes) == 0 {
		return errors.New("BatchAddCases: at least one short code required")
	}

	path := "/api/runs/" + url.PathEscape(runID) + "/cases:batch_add"
	body := map[string][]string{"test_case_codes": shortCodes}
	return c.DoJSON(ctx, "POST", path, body, nil)
}

// updateRunCaseBody is the PATCH body for /api/runs/{run_id}/cases/{short_code}.
// Mirrors the server's UpdateTestCaseInRunRequest: status (proto field 4) plus
// an optional comment (field 5, google.protobuf.StringValue → presence
// semantics). `comment` is omitted when empty so a status-only PATCH never
// clobbers an existing note: a missing field maps to a nil StringValue, which
// the handler treats as "no change".
type updateRunCaseBody struct {
	Status  string `json:"status"`
	Comment string `json:"comment,omitempty"`
}

// UpdateRunCase PATCHes a single run-case status (and optional comment) by
// short code. On 404 (case not attached to run), caller should batch_add then
// retry — the wrapper `EnsureAndUpdateRunCase` below does that automatically.
//
// comment is a free-form case-level note surfaced in the dashboard (OB-397) —
// e.g. a reporter writing the top-level failure reason when a test dies with no
// per-step error to attach. Empty comment is omitted (preserves any existing).
func (c *Client) UpdateRunCase(ctx context.Context, runID, shortCode, status, comment string) error {
	_, err := c.UpdateRunCaseRef(ctx, runID, shortCode, status, comment)
	return err
}

// RunCaseRef is the part of the server's run-case record a caller needs to
// address the row itself rather than (run, short code): its id.
type RunCaseRef struct {
	ID string `json:"id"`
	// RunID is the run's UUID (TestRunCase.run_id), whatever reference the
	// PATCH was addressed by: GetRunCasePreconditionSteps needs it.
	RunID string `json:"run_id"`
}

type updateRunCaseResponse struct {
	RunCase RunCaseRef `json:"run_case"`
}

// UpdateRunCaseRef is UpdateRunCase that also returns the run case the PATCH
// wrote. The id is what run-case-scoped writes such as LinkJiraIssue take
// (OB-1163); reading it from this response costs no extra call.
func (c *Client) UpdateRunCaseRef(ctx context.Context, runID, shortCode, status, comment string) (RunCaseRef, error) {
	if runID == "" || shortCode == "" {
		return RunCaseRef{}, errors.New("UpdateRunCase: run_id and short_code required")
	}
	if !IsValidCaseStatus(status) {
		return RunCaseRef{}, fmt.Errorf("UpdateRunCase: invalid status %q (allowed: passed, failed, skipped, blocked)", status)
	}
	path := "/api/runs/" + url.PathEscape(runID) + "/cases/" + url.PathEscape(shortCode)
	var out updateRunCaseResponse
	if err := c.DoJSON(ctx, "PATCH", path, updateRunCaseBody{Status: status, Comment: comment}, &out); err != nil {
		return RunCaseRef{}, err
	}
	return out.RunCase, nil
}

// EnsureAndUpdateRunCase PATCHes a run-case status by short code.
//
// Previously this also called BatchAddCases first as a safety net for
// the "case not yet attached" path. That was removed: the server's
// batch_add RPC requires UUIDs (val.ValidateUuid on each test_case_ids
// entry) AND uses JWT-only authorizedUser auth, so a CLI passing short
// codes via an account-scoped API key always got 400 InvalidArgument.
// Worse, the failure stopped the PATCH from running for the much-more-
// common already-attached path.
//
// Current behavior: just PATCH. If the case is not yet attached, the
// server returns 404 NotFound and we surface a hint pointing at the
// known limitation.
//
// Server-side fix planned in a follow-up Jira (analogous to OB-274 for
// case operations): migrate BatchAddTestCasesToRun to `authorize`
// (API-key path) + accept short codes. Until that lands, callers must
// pre-attach cases via the dashboard, MCP, or a run create with a plan
// that includes them.
func (c *Client) EnsureAndUpdateRunCase(ctx context.Context, runID, shortCode, status, comment string) error {
	_, err := c.EnsureAndUpdateRunCaseRef(ctx, runID, shortCode, status, comment)
	return err
}

// EnsureAndUpdateRunCaseRef is EnsureAndUpdateRunCase returning the run case
// written (see UpdateRunCaseRef).
func (c *Client) EnsureAndUpdateRunCaseRef(ctx context.Context, runID, shortCode, status, comment string) (RunCaseRef, error) {
	ref, err := c.UpdateRunCaseRef(ctx, runID, shortCode, status, comment)
	var herr *HTTPError
	if errors.As(err, &herr) && herr.StatusCode == 404 {
		return RunCaseRef{}, fmt.Errorf("case %s not attached to run %s — pre-attach via dashboard/MCP/plan first (CLI batch_add deferred until server-side fix): %w",
			shortCode, runID, err)
	}
	return ref, err
}

// UpdateRunCaseStepRequest mirrors the server's per-step PATCH body.
// Comment and FileURL are optional — most live-reporter flows only set
// Status. step_index is 1-based to match how operators count steps in
// the UI.
type UpdateRunCaseStepRequest struct {
	RunID     string `json:"-"`
	ShortCode string `json:"-"`
	StepIndex int    `json:"-"`

	Status  string `json:"status"`             // passed|failed|skipped|blocked
	Comment string `json:"comment,omitempty"`  // free-form text, shown in dashboard
	FileURL string `json:"file_url,omitempty"` // attachment URL to surface inline

	// OB-406: target a specific parametrized example by its parameter values.
	// Omitted/empty -> the single (classic, non-parametrized) run-case. When the
	// case IS parametrized, the server matches this map against the example's
	// recorded param_values and patches THAT one example only — sibling examples
	// stay untouched. Carried by the reporter as the test's per-variant data
	// (see @observo-ai/playwright-reporter's `observo-cells` annotation).
	ExampleCells map[string]string `json:"example_cells,omitempty"`
}

// UpdateRunCaseStep PATCHes a single step within a run-case by 1-based index.
// The parent case must already be attached to the run (typically because
// EnsureAndUpdateRunCase ran first for the same short code).
func (c *Client) UpdateRunCaseStep(ctx context.Context, req UpdateRunCaseStepRequest) error {
	if req.RunID == "" || req.ShortCode == "" {
		return errors.New("UpdateRunCaseStep: run_id and short_code required")
	}
	if req.StepIndex <= 0 {
		return fmt.Errorf("UpdateRunCaseStep: step_index must be >= 1 (1-based), got %d", req.StepIndex)
	}
	if !IsValidCaseStatus(req.Status) {
		return fmt.Errorf("UpdateRunCaseStep: invalid status %q", req.Status)
	}
	path := fmt.Sprintf("/api/runs/%s/cases/%s/steps/%d",
		url.PathEscape(req.RunID), url.PathEscape(req.ShortCode), req.StepIndex)
	return c.DoJSON(ctx, "PATCH", path, req, nil)
}

// UpdateRunCasePreconditionStepRequest sets the status of one shared step
// occurrence in a run case's Preconditions snapshot, addressed by its path
// (P1.2). OB-1150: the server (OB-1143) takes the path where a step number
// goes on the same per-step PATCH route, so this is that route with a path.
type UpdateRunCasePreconditionStepRequest struct {
	RunID     string `json:"-"`
	ShortCode string `json:"-"`
	Path      string `json:"-"` // P1, P1.2, P10.3.1

	Status  string `json:"status"`            // passed|failed|skipped|blocked
	Comment string `json:"comment,omitempty"` // free-form text, shown in dashboard
}

// preconditionPathRE is the path the server accepts, in the upper-case form
// the CLI sends.
var preconditionPathRE = regexp.MustCompile(`^P[1-9][0-9]*(?:\.[1-9][0-9]*)*$`)

// UpdateRunCasePreconditionStep PATCHes /api/runs/{run}/cases/{code}/steps/{path}.
// Classify a failure with ClassifyPreconditionStepError: an unknown path, a
// path naming a group, and a server too old for paths are each something the
// import reports as a warning rather than as a failed write.
func (c *Client) UpdateRunCasePreconditionStep(ctx context.Context, req UpdateRunCasePreconditionStepRequest) error {
	if req.RunID == "" || req.ShortCode == "" {
		return errors.New("UpdateRunCasePreconditionStep: run_id and short_code required")
	}
	if !preconditionPathRE.MatchString(req.Path) {
		return fmt.Errorf("UpdateRunCasePreconditionStep: invalid precondition path %q (want P1, P1.2, …)", req.Path)
	}
	if !IsValidCaseStatus(req.Status) {
		return fmt.Errorf("UpdateRunCasePreconditionStep: invalid status %q", req.Status)
	}
	path := fmt.Sprintf("/api/runs/%s/cases/%s/steps/%s",
		url.PathEscape(req.RunID), url.PathEscape(req.ShortCode), url.PathEscape(req.Path))
	return c.DoJSON(ctx, "PATCH", path, req, nil)
}

// PreconditionStepErrorKind says why the server refused a P-step write.
type PreconditionStepErrorKind int

const (
	// PreconditionStepErrOther is any other failure (network, auth, the run
	// case not attached to the run, …).
	PreconditionStepErrOther PreconditionStepErrorKind = iota
	// PreconditionStepErrUnknownPath: the run case has no occurrence at that
	// path (the case's step groups differ from what the test titles say).
	PreconditionStepErrUnknownPath
	// PreconditionStepErrGroupPath: the path names a step group, whose status
	// is derived from its steps.
	PreconditionStepErrGroupPath
	// PreconditionStepErrUnsupported: the server predates P-steps (OB-1143)
	// and rejects a path as a malformed step_id.
	PreconditionStepErrUnsupported
)

// grpcStatusBody is the grpc-gateway error body: {"code": 5, "message": "…"}.
type grpcStatusBody struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// gRPC codes the gateway puts in the body. The HTTP status alone cannot tell
// InvalidArgument from FailedPrecondition: both are 400.
const (
	grpcInvalidArgument    = 3
	grpcNotFound           = 5
	grpcFailedPrecondition = 9
)

// ClassifyPreconditionStepError reads the gRPC code and message the server
// put in an error response to UpdateRunCasePreconditionStep.
//
// The messages are matched as well as the codes because a code alone is
// ambiguous: NotFound is also what a run case not attached to the run gets,
// and InvalidArgument is also a bad status. The phrases matched are the ones
// the server writes for exactly these cases (gapi/rpc_run_precondition_steps.go
// and the pre-OB-1143 step_id validation of UpdateTestRunCaseStep).
func ClassifyPreconditionStepError(err error) PreconditionStepErrorKind {
	var herr *HTTPError
	if !errors.As(err, &herr) {
		return PreconditionStepErrOther
	}
	var body grpcStatusBody
	if json.Unmarshal([]byte(herr.Body), &body) != nil {
		return PreconditionStepErrOther
	}
	msg := strings.ToLower(body.Message)
	switch {
	case body.Code == grpcNotFound && strings.Contains(msg, "precondition step not found"):
		return PreconditionStepErrUnknownPath
	case body.Code == grpcFailedPrecondition && strings.Contains(msg, "step group"):
		return PreconditionStepErrGroupPath
	case body.Code == grpcInvalidArgument && strings.Contains(msg, "invalid step_id"):
		return PreconditionStepErrUnsupported
	}
	return PreconditionStepErrOther
}

// RunCasePreconditionStep is one row of a run case's Preconditions snapshot
// (the server's RunCasePreconditionStep, OB-1143): a group occurrence or a
// shared step occurrence at a path. Only what the CLI reads is mirrored.
type RunCasePreconditionStep struct {
	Path string `json:"path"`
	Kind string `json:"kind"` // "group" | "step"
	// Name is a group's name (kind group).
	Name string `json:"name"`
	// Action and Expected are a step's texts (kind step), with <<param>>
	// resolved from the run case's parameter values.
	Action   string `json:"action"`
	Expected string `json:"expected"`
	Status   string `json:"status"`
}

type getRunCaseResponse struct {
	PreconditionSteps []RunCasePreconditionStep `json:"precondition_steps"`
}

// GetRunCasePreconditionSteps reads the Preconditions snapshot of a run case:
// GET /api/runs/{run}/cases/{code} (GetTestRunCase), field precondition_steps.
// The server takes only a run UUID on this route, not a run key, and refuses
// a parametrized case without an example row with InvalidArgument. A server
// from before OB-1143 has no such field, and the gateway leaves an empty
// list out, so both read as no rows.
func (c *Client) GetRunCasePreconditionSteps(ctx context.Context, runID, shortCode string) ([]RunCasePreconditionStep, error) {
	if runID == "" || shortCode == "" {
		return nil, errors.New("GetRunCasePreconditionSteps: run_id and short_code required")
	}
	path := "/api/runs/" + url.PathEscape(runID) + "/cases/" + url.PathEscape(shortCode)
	var out getRunCaseResponse
	if err := c.DoJSON(ctx, "GET", path, nil, &out); err != nil {
		return nil, err
	}
	return out.PreconditionSteps, nil
}
