package knownbugs

import (
	"reflect"
	"testing"

	"github.com/observo-ai/observo-cli/internal/jvm"
)

func TestFromReferences(t *testing.T) {
	cases := []struct {
		name string
		refs []jvm.Reference
		want []Bug
	}{
		{"an issue with a Jira URL is sent as the URL, so the server checks its site",
			[]jvm.Reference{{Kind: "ticket", Value: "PD-742", URL: "https://acme.atlassian.net/browse/PD-742"}},
			[]Bug{{URL: "https://acme.atlassian.net/browse/PD-742", Ref: "PD-742"}}},
		{"an issue with no URL is its key, upper-cased",
			[]jvm.Reference{{Kind: "ticket", Value: " pd-742 "}},
			[]Bug{{Key: "PD-742", Ref: "PD-742"}}},
		{"an issue whose URL cannot be read is NOT turned into our site's key",
			[]jvm.Reference{
				{Kind: "ticket", Value: "PD-742", URL: "http://jira.corp/browse/PD-742"},
				{Kind: "ticket", Value: "PD-7", URL: "https://linear.app/t/issue/PD-7/title"},
			},
			nil},
		{"an issue that is no Jira key and has no Jira URL is not sent",
			[]jvm.Reference{{Kind: "ticket", Value: "#12", URL: "https://github.com/a/b/issues/12"}},
			nil},
		{"a link only when it is a Jira issue URL",
			[]jvm.Reference{
				{Kind: "link", Value: "https://docs.acme.io/x", URL: "https://docs.acme.io/x"},
				{Kind: "link", Value: "https://acme.atlassian.net/browse/PD-9", URL: "https://acme.atlassian.net/browse/PD-9"},
			},
			[]Bug{{URL: "https://acme.atlassian.net/browse/PD-9", Ref: "PD-9"}}},
		{"a link with a key-looking name but no URL is not a Jira URL",
			[]jvm.Reference{{Kind: "link", Value: "PD-9", Label: "PD-9"}},
			nil},
		{"the same issue on one site twice is sent once",
			[]jvm.Reference{
				{Kind: "ticket", Value: "PD-9", URL: "https://acme.atlassian.net/browse/PD-9"},
				{Kind: "link", Value: "https://ACME.atlassian.net/browse/pd-9", URL: "https://ACME.atlassian.net/browse/pd-9"},
			},
			[]Bug{{URL: "https://acme.atlassian.net/browse/PD-9", Ref: "PD-9"}}},
		{"another site's PD-9 does not hide the bare PD-9 of ours",
			[]jvm.Reference{
				{Kind: "link", Value: "https://other.atlassian.net/browse/PD-9", URL: "https://other.atlassian.net/browse/PD-9"},
				{Kind: "ticket", Value: "PD-9"},
			},
			[]Bug{{URL: "https://other.atlassian.net/browse/PD-9", Ref: "PD-9"}, {Key: "PD-9", Ref: "PD-9"}}},
		{"an unknown kind is ignored",
			[]jvm.Reference{{Kind: "tms", Value: "PD-1"}},
			nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := FromReferences(c.refs); !reflect.DeepEqual(got, c.want) {
				t.Errorf("got %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestKeyShapeIsTheServersGrammar(t *testing.T) {
	for k, want := range map[string]bool{
		"PD-742": true, "pd-1": true, "A_B2-10": true,
		"-1": false, "PD-": false, "PD": false, "1PD-2": false, "PD-1a": false,
		"PD-1\n": false, "PD 1-2": false, "PD-1?x=1": false, "": false,
	} {
		if keyShape(k) != want {
			t.Errorf("keyShape(%q) = %v, want %v", k, !want, want)
		}
	}
}

func TestFromURLRefusesWhatTheServerWould(t *testing.T) {
	for _, raw := range []string{
		"http://acme.atlassian.net/browse/PD-1",     // not https
		"/browse/PD-1",                              // no host
		"https://acme.atlassian.net/browse/PD-1%0A", // decoded newline
		"https://acme.atlassian.net/browse/",        // no key
	} {
		if b, ok := fromURL(raw); ok {
			t.Errorf("fromURL(%q) = %+v, want refused", raw, b)
		}
	}
}

func TestFromAnnotations(t *testing.T) {
	got := FromAnnotations([]Annotation{
		{Type: "issue", Description: "PD-742"},
		{Type: "Issue", Description: "https://acme.atlassian.net/browse/PD-750"},
		{Type: "issue", Description: "https://github.com/microsoft/playwright/issues/23180"},
		{Type: "slow"},
		{Type: "issue", Description: "pd-742"},
		{Type: "issue"},
	})
	want := []Bug{
		{Key: "PD-742", Ref: "PD-742"},
		{URL: "https://acme.atlassian.net/browse/PD-750", Ref: "PD-750"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestExplains(t *testing.T) {
	for s, want := range map[string]bool{"failed": true, "skipped": true, "blocked": true, "passed": false, "": false} {
		if Explains(s) != want {
			t.Errorf("Explains(%q) = %v", s, !want)
		}
	}
}
