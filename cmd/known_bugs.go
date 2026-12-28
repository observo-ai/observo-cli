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
	Attached      int // newly attached to a run case (in a dry run: would be)
	AlreadyLinked int // the run case named it already: nothing written
	Errors        int // refused or failed; kept apart from the command's own errors
}

// pendingBugs keeps, per code, the status written LAST and that result's own
// bugs. Two results can share a code (a Playwright spec
// generated in a loop, a parametrized JVM method), and the run case ends at
// the last writer's status — so whether a bug is shown is decided on that, once
// every result is in, never on the one result that happened to fail.
type pendingBugs struct {
	order  []string
	byCode map[string]*pendingCase
}

type pendingCase struct {
	runCaseID  string
	status     string
	bugs       []knownbugs.Bug
	unreadable []string
}

// record notes that code's run case was written with status, carrying bugs.
func (p *pendingBugs) record(code, runCaseID, status string, bugs []knownbugs.Bug) {
	if p.byCode == nil {
		p.byCode = map[string]*pendingCase{}
	}
	c, ok := p.byCode[code]
	if !ok {
		c = &pendingCase{}
		p.byCode[code] = c
		p.order = append(p.order, code)
	}
	if runCaseID != "" {
		c.runCaseID = runCaseID
	}
	// The last writer's status AND its bugs: a passing result's annotation is
	// not the known cause of a later result's failure.
	c.status = status
	c.bugs = bugs
	c.unreadable = nil
}

// recordUnreadable notes tickets of code's last writer that cannot be sent.
func (p *pendingBugs) recordUnreadable(code string, urls []string) {
	if c, ok := p.byCode[code]; ok {
		c.unreadable = urls
	}
}

// anyAttachable reports whether some code would get a bug on its final status.
func (p *pendingBugs) anyAttachable() bool {
	for _, c := range p.byCode {
		if len(c.bugs) > 0 && knownbugs.Explains(c.status) {
			return true
		}
	}
	return false
}

// flush attaches each code's bugs when its final status is one a bug explains.
func (p *pendingBugs) flush(ctx context.Context, client *api.Client, stderr io.Writer,
	project string, dryRun bool, t *knownBugTally) {
	for _, code := range p.order {
		c := p.byCode[code]
		if !knownbugs.Explains(c.status) {
			continue
		}
		for _, u := range c.unreadable {
			fmt.Fprintf(stderr, "note: %s: issue %s is not an https Jira issue URL, so it was not attached\n", code, u)
		}
		if len(c.bugs) == 0 {
			continue
		}
		if !dryRun && c.runCaseID == "" {
			fmt.Fprintf(stderr, "warn: %s: the server did not return the run case, so its known bugs were not attached\n", code)
			t.Errors++
			continue
		}
		attachKnownBugs(ctx, client, stderr, project, c.runCaseID, code, knownbugs.Dedup(c.bugs), dryRun, t)
	}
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
			t.Attached++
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
