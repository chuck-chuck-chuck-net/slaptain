package e2e_test

import (
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// The post-suite gate's verdict on one fixture SlapdUser observed at every
// site (fixture_accounts_test.go). Each case breaks one thing a run can break;
// the verdict must name the account, the site, the pod and what broke.
func TestFixtureAccountProblems(t *testing.T) {
	const (
		csn     = "20261217101500.123456Z#000000#001#000000"
		created = "20261217101500Z"
	)
	site := func(name string) fixtureAccountObs {
		return fixtureAccountObs{
			site: name, user: "readonly", found: true, generation: 3,
			conditions: []metav1.Condition{
				{Type: "Ready", Status: metav1.ConditionTrue, Reason: "Converged", ObservedGeneration: 3},
				{Type: "PasswordInSync", Status: metav1.ConditionTrue, Reason: "InSync", ObservedGeneration: 3},
			},
			pods: []fixtureAccountPod{
				{name: "slapd-0", csn: csn, created: created, modified: created},
				{name: "slapd-1", csn: csn, created: created, modified: created},
				{name: "slapd-readonly-0", csn: csn, created: created, modified: created},
			},
		}
	}
	setCond := func(o *fixtureAccountObs, typ string, status metav1.ConditionStatus, reason string) {
		for i := range o.conditions {
			if o.conditions[i].Type == typ {
				o.conditions[i].Status, o.conditions[i].Reason = status, reason
			}
		}
	}
	dropCond := func(o *fixtureAccountObs, typ string) {
		var keep []metav1.Condition
		for _, c := range o.conditions {
			if c.Type != typ {
				keep = append(keep, c)
			}
		}
		o.conditions = keep
	}

	cases := []struct {
		name     string
		mutate   func(s1, s2 *fixtureAccountObs) // site-1, site-2
		problems []string                        // substrings, in order; nil = healthy
	}{
		{name: "healthy"},
		{name: "SlapdUser gone at one site",
			mutate:   func(_, s2 *fixtureAccountObs) { s2.found = false },
			problems: []string{"readonly at site-2: the SlapdUser is gone"}},
		{name: "Ready False",
			mutate:   func(_, s2 *fixtureAccountObs) { setCond(s2, "Ready", metav1.ConditionFalse, "PasswordNotInSync") },
			problems: []string{"readonly at site-2: Ready is False/PasswordNotInSync"}},
		{name: "Ready absent",
			mutate:   func(s1, _ *fixtureAccountObs) { dropCond(s1, "Ready") },
			problems: []string{"readonly at site-1: no Ready condition"}},
		{name: "conditions for an older generation",
			mutate: func(s1, _ *fixtureAccountObs) { s1.generation = 4 },
			problems: []string{"readonly at site-1: Ready is for generation 3",
				"readonly at site-1: PasswordInSync is for generation 3"}},
		{name: "a fresh pass wrote the password",
			mutate:   func(_, s2 *fixtureAccountObs) { setCond(s2, "PasswordInSync", metav1.ConditionTrue, "Converged") },
			problems: []string{"readonly at site-2: PasswordInSync is True/Converged, want True/InSync"}},
		{name: "PasswordInSync absent",
			mutate:   func(_, s2 *fixtureAccountObs) { dropCond(s2, "PasswordInSync") },
			problems: []string{"readonly at site-2: no PasswordInSync condition"}},
		{name: "a pod refuses the password",
			mutate:   func(_, s2 *fixtureAccountObs) { s2.pods[1].bindErr = "Invalid Credentials" },
			problems: []string{"readonly at site-2: slapd-1: bind with the Secret's password failed: Invalid Credentials"}},
		{name: "the entry was modified since its add, everywhere",
			mutate: func(s1, s2 *fixtureAccountObs) {
				for _, o := range []*fixtureAccountObs{s1, s2} {
					for i := range o.pods {
						o.pods[i].modified = "20261217113000Z"
						o.pods[i].csn = "20261217113000.000001Z#000000#001#000000"
					}
				}
			},
			problems: []string{
				`readonly at site-1: slapd-0: modified since its add: modifyTimestamp "20261217113000Z", createTimestamp "20261217101500Z"`,
				"readonly at site-1: slapd-1: modified", "readonly at site-1: slapd-readonly-0: modified",
				"readonly at site-2: slapd-0: modified", "readonly at site-2: slapd-1: modified",
				"readonly at site-2: slapd-readonly-0: modified"}},
		{name: "entryCSN differs between sites",
			mutate:   func(_, s2 *fixtureAccountObs) { s2.pods[2].csn = "20261217101501.000000Z#000000#011#000000" },
			problems: []string{"readonly at site-2: slapd-readonly-0: entryCSN 20261217101501.000000Z#000000#011#000000, but site-1/slapd-0 has " + csn}},
		{name: "no timestamps read",
			mutate:   func(s1, _ *fixtureAccountObs) { s1.pods[0].created, s1.pods[0].modified = "", "" },
			problems: []string{`readonly at site-1: slapd-0: modified since its add: modifyTimestamp "", createTimestamp ""`}},
		{name: "the entry is gone from a pod",
			mutate:   func(s1, _ *fixtureAccountObs) { s1.pods[0].csn = "" },
			problems: []string{"readonly at site-1: slapd-0: entry absent"}},
		{name: "the entry is unreadable on a pod",
			mutate:   func(s1, _ *fixtureAccountObs) { s1.pods[0].readErr = "connection refused" },
			problems: []string{"readonly at site-1: slapd-0: entry unreadable: connection refused"}},
		{name: "no pod observed",
			mutate:   func(_, s2 *fixtureAccountObs) { s2.pods = nil },
			problems: []string{"readonly at site-2: no pod observed"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s1, s2 := site("site-1"), site("site-2")
			if c.mutate != nil {
				c.mutate(&s1, &s2)
			}
			got := fixtureAccountProblems([]fixtureAccountObs{s1, s2})
			if len(got) != len(c.problems) {
				t.Fatalf("got %d problems, want %d: %q", len(got), len(c.problems), got)
			}
			for i, p := range got {
				if !strings.Contains(p, c.problems[i]) {
					t.Errorf("problem %d is %q, want it to contain %q", i, p, c.problems[i])
				}
			}
		})
	}
}
