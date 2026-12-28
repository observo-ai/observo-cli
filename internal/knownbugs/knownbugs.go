// Package knownbugs turns the bug references a test report carries — Allure
// @Issue / @Link, Playwright `issue` annotations — into Jira issues to attach to
// a run case as the known cause of its result (OB-1163).
//
// It decides only WHAT is attachable. Whether the issue is on the project's
// Jira site, and whether the caller may name it, is the server's call
// (LinkJiraIssue, OB-1162): a URL is sent as a URL precisely so the server can
// refuse a ticket from another Jira that happens to share a key with ours.
package knownbugs

import (
	"net/url"
	"strings"

	"github.com/observo-ai/observo-cli/internal/jvm"
)

// Bug is one Jira issue to attach. Exactly one of Key or URL is set; Ref is the
// upper-cased key either way, used to name it in output and to send it once.
type Bug struct {
	Key string
	URL string
	Ref string
}

// identity is what makes two bugs the same: the key AND the site it was named
// on. A bare key means the project's site, so it is not the same as PD-9 on a
// URL naming another site — dropping either would lose the one the server
// accepts. The same issue named twice on one site still goes once.
func (b Bug) identity() string {
	host := ""
	if b.URL != "" {
		if u, err := url.Parse(b.URL); err == nil {
			host = strings.ToLower(u.Host)
		}
	}
	return host + "|" + b.Ref
}

// keyShape is the server's Jira-key grammar (jiraIssueKeyPattern): a project
// key, a dash, a number. Anything else would be refused, so it is not sent.
func keyShape(s string) bool {
	dash := strings.LastIndexByte(s, '-')
	if dash < 1 || dash == len(s)-1 {
		return false
	}
	head, num := s[:dash], s[dash+1:]
	if !isLetter(head[0]) {
		return false
	}
	for i := 1; i < len(head); i++ {
		if !isLetter(head[i]) && !isDigit(head[i]) && head[i] != '_' {
			return false
		}
	}
	for i := 0; i < len(num); i++ {
		if !isDigit(num[i]) {
			return false
		}
	}
	return true
}

func isLetter(b byte) bool { return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') }
func isDigit(b byte) bool  { return b >= '0' && b <= '9' }

// fromKey is a bare key: resolved by the server against the project's site.
func fromKey(raw string) (Bug, bool) {
	k := strings.TrimSpace(raw)
	if !keyShape(k) {
		return Bug{}, false
	}
	k = strings.ToUpper(k)
	return Bug{Key: k, Ref: k}, true
}

// fromURL is an https URL whose last path segment is a Jira key — the shape of
// <site>/browse/PD-7. A GitHub issue, a wiki page or a dashboard link has no
// such segment and is not a Jira issue, so it is left alone rather than sent to
// be refused.
func fromURL(raw string) (Bug, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || !strings.EqualFold(u.Scheme, "https") {
		return Bug{}, false
	}
	segs := strings.Split(strings.Trim(u.Path, "/"), "/")
	last := segs[len(segs)-1]
	if !keyShape(last) {
		return Bug{}, false
	}
	return Bug{URL: strings.TrimSpace(raw), Ref: strings.ToUpper(last)}, true
}

// fromValue reads a value that may be either form — an Allure @Issue name, a
// Playwright annotation description.
func fromValue(raw string) (Bug, bool) {
	if b, ok := fromKey(raw); ok {
		return b, true
	}
	return fromURL(raw)
}

// FromReferences picks the attachable bugs out of a test's Allure references.
// A ticket (@Issue) is its URL when it has one — and nothing when that URL is
// not a Jira issue URL — else its key; a
// link (@Link) only when its URL is a Jira issue URL. tms links never reach
// here — they are Observo's own join (OB-551). Each issue appears once, by key.
func FromReferences(refs []jvm.Reference) []Bug {
	var out []Bug
	seen := map[string]bool{}
	add := func(b Bug, ok bool) {
		if ok && !seen[b.identity()] {
			seen[b.identity()] = true
			out = append(out, b)
		}
	}
	for _, r := range refs {
		switch r.Kind {
		case jvm.RefKindTicket:
			// A URL names the site, so it is sent as the URL and the server
			// refuses a ticket from another Jira that shares the key. One
			// this cannot read (http, a self-hosted Jira, another tracker's
			// slug) is sent as NOTHING: turning it into the bare key would
			// attach the project's own ticket of that number instead. The
			// bare key only when the report has no URL at all (no issue
			// link pattern configured), and then it means the project's site.
			if strings.TrimSpace(r.URL) != "" {
				add(fromURL(r.URL))
			} else {
				add(fromKey(r.Value))
			}
		case jvm.RefKindLink:
			add(fromURL(r.URL))
		}
	}
	return out
}

// UnreadableTickets names the @Issue tickets FromReferences dropped because
// their URL is not a Jira issue URL it can send (http, a self-hosted Jira, an
// other tracker's slug) — so a push can say why a ticket it carries was not
// attached, rather than report nothing.
func UnreadableTickets(refs []jvm.Reference) []string {
	var out []string
	for _, r := range refs {
		if r.Kind != jvm.RefKindTicket || strings.TrimSpace(r.URL) == "" {
			continue
		}
		if _, ok := fromURL(r.URL); !ok {
			out = append(out, r.URL)
		}
	}
	return out
}

// Annotation is a Playwright test annotation: `{ type: 'issue', description }`.
type Annotation struct {
	Type        string
	Description string
}

// FromAnnotations picks the attachable bugs out of Playwright annotations of
// type `issue` (case-insensitive), whose description is a key or a URL.
func FromAnnotations(anns []Annotation) []Bug {
	var out []Bug
	seen := map[string]bool{}
	for _, a := range anns {
		if !strings.EqualFold(strings.TrimSpace(a.Type), "issue") {
			continue
		}
		if b, ok := fromValue(a.Description); ok && !seen[b.identity()] {
			seen[b.identity()] = true
			out = append(out, b)
		}
	}
	return out
}

// Dedup drops a bug already in the list by identity, keeping the first.
func Dedup(bugs []Bug) []Bug {
	var out []Bug
	seen := map[string]bool{}
	for _, b := range bugs {
		if !seen[b.identity()] {
			seen[b.identity()] = true
			out = append(out, b)
		}
	}
	return out
}

// Explains reports whether a known bug is shown for a run case with this
// status. A failure, a skip, or a block (timed out, interrupted) can be the
// bug's doing; a pass cannot, so a green test gets nothing even when it carries
// the annotation.
func Explains(runCaseStatus string) bool {
	switch runCaseStatus {
	case "failed", "skipped", "blocked":
		return true
	default:
		return false
	}
}
