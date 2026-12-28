package api

import (
	"context"
	"errors"
)

// LinkJiraIssueRequest attaches an existing Jira issue to a run case
// (OB-1162). Exactly one of IssueKey or IssueURL is set. A bare key is resolved
// against the project's Jira site; a URL must be on that site, which is how a
// link to another Jira's PD-7 is refused instead of naming ours.
type LinkJiraIssueRequest struct {
	ProjectID string `json:"project_id"`
	RunCaseID string `json:"run_case_id"`
	IssueKey  string `json:"issue_key,omitempty"`
	IssueURL  string `json:"issue_url,omitempty"`
}

// LinkJiraIssueResponse is what the server recorded. AlreadyLinked means the
// run case named this issue before the call — the server changed nothing, so a
// re-push of the same run is idempotent.
type LinkJiraIssueResponse struct {
	ID            string `json:"id"`
	IssueKey      string `json:"issue_key"`
	IssueURL      string `json:"issue_url"`
	Summary       string `json:"summary"`
	AlreadyLinked bool   `json:"already_linked"`
}

// LinkJiraIssue attaches an existing Jira issue to a run case. It files nothing
// in Jira and records no coverage: the issue is shown on the run case as the
// known cause of its result, and the run's status is untouched.
func (c *Client) LinkJiraIssue(ctx context.Context, req LinkJiraIssueRequest) (*LinkJiraIssueResponse, error) {
	if req.ProjectID == "" || req.RunCaseID == "" {
		return nil, errors.New("LinkJiraIssue: project_id and run_case_id required")
	}
	if (req.IssueKey == "") == (req.IssueURL == "") {
		return nil, errors.New("LinkJiraIssue: exactly one of issue_key or issue_url required")
	}
	var out LinkJiraIssueResponse
	if err := c.DoJSON(ctx, "POST", "/api/integrations/jira/issue/link", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
