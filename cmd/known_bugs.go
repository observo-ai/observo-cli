package cmd

import (
	"context"
	"fmt"
	"io"

	"github.com/observo-ai/observo-cli/internal/api"
	"github.com/observo-ai/observo-cli/internal/knownbugs"
)

// knownBugTally counts what attachKnownBugs did, for a command's summary.
type knownBugTally struct {
	Attached      int // newly attached to a run case
	AlreadyLinked int // the run case named it already: nothing written
	Errors        int
}

// attachKnownBugs attaches each bug to the run case as the known cause of its
// result (OB-1163). Non-fatal, as references are in `jvm import`: a refusal —
// no Jira integration, a ticket outside the caller's Jira projects, a URL on
// another site — warns and counts, and the push goes on. The run case's status
// is never touched by it.
func attachKnownBugs(ctx context.Context, client *api.Client, stderr io.Writer,
	project, runCaseID, code string, bugs []knownbugs.Bug, dryRun bool, t *knownBugTally) {
	for _, b := range bugs {
		if dryRun {
			fmt.Fprintf(stderr, "would attach known bug %s to %s\n", b.Ref, code)
			continue
		}
		res, err := client.LinkJiraIssue(ctx, api.LinkJiraIssueRequest{
			ProjectID: project, RunCaseID: runCaseID, IssueKey: b.Key, IssueURL: b.URL,
		})
		if err != nil {
			fmt.Fprintf(stderr, "warn: attach known bug %s to %s: %v\n", b.Ref, code, err)
			t.Errors++
			continue
		}
		if res.AlreadyLinked {
			t.AlreadyLinked++
		} else {
			t.Attached++
		}
	}
}
