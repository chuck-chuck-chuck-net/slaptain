package e2e_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// The fixture's service accounts (ADR-060). Each resource set declares its
// accounts as SlapdUsers next to its SlapdDatabase; tests/e2e.sh delivers them
// through charts/slapd-mesh, so every site carries the same SlapdUser, and the
// same Secret from the plain manifests.
//
// e2e.sh runs this spec (E2E_FIXTURE_ACCOUNTS=1) as a gate after every run of
// the suite, next to the DataPresent and refresh-storm gates; the first such
// run is the end of `setup`, where it is the wait the readpw specs rely on.
// For every fixture SlapdUser at every site, from a reconcile that starts
// after the gate wiped its status: Ready=True/Converged,
// PasswordInSync=True/InSync, a bind with the Secret's password on every pod,
// one entryCSN on every pod of every site, and modifyTimestamp equal to
// createTimestamp on every pod: nothing has modified the entry since its add.
//
// slapd keeps that last fact itself: an add sets both timestamps from the one
// CSN (slap_add_opattrs), a modify replaces modifyTimestamp (slap_mods_opattrs),
// and replication carries both. No spec writes a fixture account, and the
// operator writes nothing to a converged one (ADR-001), so a moved
// modifyTimestamp is a finding.

const (
	// fixtureAccountsSelector picks the fixture's SlapdUsers: the ones
	// charts/slapd-mesh rendered. The specs' own carry suLabel instead.
	fixtureAccountsSelector = "app.kubernetes.io/name"
	fixtureAccountsChart    = "slapd-mesh"
	// fixtureAccountsBudget covers, at the end of setup, creation at a site
	// whose parent arrives by replication (ParentMissing is retried every
	// 30 s) and the entry reaching every pod of every site.
	fixtureAccountsBudget = 5 * time.Minute
)

// fixtureAccountPod is one pod's view of the account. An empty csn with no
// readErr is an absent entry.
type fixtureAccountPod struct {
	name              string
	csn               string
	created, modified string // createTimestamp, modifyTimestamp
	readErr, bindErr  string
}

// fixtureAccountObs is one fixture SlapdUser at one site.
type fixtureAccountObs struct {
	site, user string
	found      bool // the SlapdUser exists at the site
	generation int64
	conditions []metav1.Condition
	pods       []fixtureAccountPod
}

// fixtureAccountProblems judges one account, observed at every site. Every
// problem names the account and the site, and the pod where there is one.
func fixtureAccountProblems(obs []fixtureAccountObs) []string {
	var out []string
	var refCSN, refAt string // the first entryCSN seen, and where
	for _, o := range obs {
		add := func(format string, args ...any) {
			out = append(out, fmt.Sprintf("%s at %s: ", o.user, o.site)+fmt.Sprintf(format, args...))
		}
		if !o.found {
			add("the SlapdUser is gone")
		} else {
			for _, want := range []struct{ typ, reason string }{{"Ready", "Converged"}, {"PasswordInSync", "InSync"}} {
				c := meta.FindStatusCondition(o.conditions, want.typ)
				switch {
				case c == nil:
					add("no %s condition", want.typ)
				case c.ObservedGeneration != o.generation:
					add("%s is for generation %d, the spec is at %d", want.typ, c.ObservedGeneration, o.generation)
				case c.Status != metav1.ConditionTrue || c.Reason != want.reason:
					add("%s is %s/%s, want True/%s: %s", want.typ, c.Status, c.Reason, want.reason, c.Message)
				}
			}
		}
		if len(o.pods) == 0 {
			add("no pod observed")
		}
		for _, p := range o.pods {
			switch {
			case p.readErr != "":
				add("%s: entry unreadable: %s", p.name, p.readErr)
			case p.csn == "":
				add("%s: entry absent", p.name)
			default:
				if p.created == "" || p.modified != p.created {
					add("%s: modified since its add: modifyTimestamp %q, createTimestamp %q",
						p.name, p.modified, p.created)
				}
				if refCSN == "" {
					refCSN, refAt = p.csn, o.site+"/"+p.name
				} else if p.csn != refCSN {
					add("%s: entryCSN %s, but %s has %s", p.name, p.csn, refAt, refCSN)
				}
			}
			if p.bindErr != "" {
				add("%s: bind with the Secret's password failed: %s", p.name, p.bindErr)
			}
		}
	}
	return out
}

var _ = func() bool {
	if os.Getenv("E2E_FIXTURE_ACCOUNTS") != "1" {
		return false
	}
	Describe("fixture service accounts", Label("fixture-accounts"), func() {
		It("are converged, bind, and are unmodified since their add, at every site", func(ctx SpecContext) {
			sites := suSitesFrom(ctx, "E2E_FIXTURE_SITES")
			Expect(sites).NotTo(BeEmpty(), "E2E_FIXTURE_SITES names no site")
			checkFixtureAccounts(ctx, sites)
		}, NodeTimeout(15*time.Minute))
	})
	return true
}()

func checkFixtureAccounts(ctx SpecContext, sites []suSite) {
	// The fixture's SlapdUsers at any site; one missing at some site is
	// reported there by the verdict.
	dns := map[string]string{}
	for _, site := range sites {
		var list ldapv1alpha1.SlapdUserList
		Expect(site.crd.List(ctx, &list, client.InNamespace(namespace),
			client.MatchingLabels{fixtureAccountsSelector: fixtureAccountsChart})).To(Succeed(),
			"list the fixture SlapdUsers at %s", site.name)
		for _, su := range list.Items {
			dns[su.Name] = su.Spec.DN
		}
	}
	Expect(dns).NotTo(BeEmpty(), "no fixture SlapdUser at any site: the gate would check nothing")
	names := make([]string, 0, len(dns))
	for name := range dns {
		names = append(names, name)
	}
	sort.Strings(names)
	pods := map[string][]suPod{}
	for _, site := range sites {
		pods[site.name] = suPods(ctx, site)
	}

	// A status written earlier says nothing about now: the ppolicy specs, for
	// one, make every account of the database PolicyUndetermined while their
	// rule exists, and nothing reconciles it back until the resync. An empty
	// status is filled by a pass that starts after this.
	By("wiping each fixture SlapdUser's status at every site, so the verdict is from a reconcile that starts now")
	for _, site := range sites {
		for _, name := range names {
			wipeFixtureAccountStatus(ctx, site, name)
		}
	}

	By(fmt.Sprintf("checking %d fixture SlapdUser(s) at %d site(s)", len(names), len(sites)))
	Eventually(ctx, func() error {
		var problems []string
		for _, name := range names {
			var obs []fixtureAccountObs
			for _, site := range sites {
				o, err := observeFixtureAccount(ctx, site, name, dns[name], pods[site.name])
				if err != nil {
					return err
				}
				obs = append(obs, o)
			}
			problems = append(problems, fixtureAccountProblems(obs)...)
		}
		if len(problems) > 0 {
			return errors.New(strings.Join(problems, "\n"))
		}
		return nil
	}).WithTimeout(fixtureAccountsBudget).WithPolling(5*time.Second).Should(Succeed(),
		"every fixture service account must be converged, bind, and be unmodified since its add, at every site")
	fmt.Fprintf(GinkgoWriter, "FIXTURE ACCOUNTS: %v unmodified since their add at %d site(s)\n", names, len(sites))
}

// observeFixtureAccount reads one account at one site. The error is for a
// read the verdict cannot use (the API server); everything about the account
// itself goes into the observation.
func observeFixtureAccount(ctx context.Context, site suSite, name, dn string, pods []suPod) (fixtureAccountObs, error) {
	o := fixtureAccountObs{site: site.name, user: name}
	su := &ldapv1alpha1.SlapdUser{}
	err := site.crd.Get(ctx, nsName(namespace, name), su)
	switch {
	case apierrors.IsNotFound(err):
	case err != nil:
		return o, fmt.Errorf("get SlapdUser %s at %s: %w", name, site.name, err)
	default:
		o.found, o.generation, o.conditions = true, su.Generation, su.Status.Conditions
	}

	pw, pwErr := "", ""
	switch {
	case !o.found:
		pwErr = "no SlapdUser to name the Secret"
	case su.Spec.Password == nil:
		pwErr = "spec.password is unset"
	default:
		ref := su.Spec.Password.SecretRef
		sec, err := site.k8s.CoreV1().Secrets(namespace).Get(ctx, ref.Name, metav1.GetOptions{})
		if err != nil {
			pwErr = fmt.Sprintf("Secret %s: %v", ref.Name, err)
		} else if pw = string(sec.Data[ref.Key]); pw == "" {
			pwErr = fmt.Sprintf("Secret %s has no value under %s", ref.Name, ref.Key)
		}
	}

	for _, p := range pods {
		op := fixtureAccountPod{name: p.name, bindErr: pwErr}
		if e, err := suReadEntry(p, dn, "entryCSN", "createTimestamp", "modifyTimestamp"); err != nil {
			op.readErr = err.Error()
		} else if e != nil {
			op.csn = e.GetAttributeValue("entryCSN")
			op.created = e.GetAttributeValue("createTimestamp")
			op.modified = e.GetAttributeValue("modifyTimestamp")
		}
		if pwErr == "" {
			if err := suTryBind(p, dn, pw); err != nil {
				op.bindErr = err.Error()
			}
		}
		o.pods = append(o.pods, op)
	}
	return o, nil
}

// wipeFixtureAccountStatus empties a fixture SlapdUser's status; a missing
// one is left for the verdict to report.
func wipeFixtureAccountStatus(ctx context.Context, site suSite, name string) {
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		su := &ldapv1alpha1.SlapdUser{}
		if err := site.crd.Get(ctx, nsName(namespace, name), su); err != nil {
			return err
		}
		su.Status = ldapv1alpha1.SlapdUserStatus{}
		return site.crd.Status().Update(ctx, su)
	})
	if !apierrors.IsNotFound(err) {
		Expect(err).NotTo(HaveOccurred(), "wipe the status of SlapdUser %s at %s", name, site.name)
	}
}
