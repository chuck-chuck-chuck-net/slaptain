package controller

import (
	"reflect"
	"strings"
	"testing"
	"time"

	ldap "github.com/go-ldap/ldap/v3"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

const (
	tsCluster = "c1"
	tsDB      = "olcDatabase={3}mdb,cn=config"
	tsLogDB   = "olcDatabase={2}mdb,cn=config"
	tsProv    = "olcOverlay={0}syncprov," + tsDB
	tsLog     = "olcOverlay={1}accesslog," + tsDB
	tsJrnl    = "cn=accesslog-example-db"
	tsCreate  = "20261210204312Z"

	tsAttrCreate = "createTimestamp"
	tsAttrSuffix = "olcSuffix"
	tsAttrLogDB  = "olcAccessLogDB"
)

func tsEntry(dn string, attrs map[string][]string) *ldap.Entry { return ldap.NewEntry(dn, attrs) }

// journalBacked is one data database with a journal, its syncprov overlay
// carrying the given source values.
func journalBacked(source ...string) []*ldap.Entry {
	prov := map[string][]string{tsAttrCreate: {tsCreate}}
	if len(source) > 0 {
		prov["olcSpSessionlogSource"] = source
	}
	return []*ldap.Entry{
		tsEntry(tsLogDB, map[string][]string{tsAttrSuffix: {tsJrnl}}),
		tsEntry(tsDB, map[string][]string{tsAttrSuffix: {sfxA}}),
		tsEntry(tsProv, prov),
		tsEntry(tsLog, map[string][]string{tsAttrLogDB: {tsJrnl}}),
	}
}

func TestReadJournalSources(t *testing.T) {
	created := time.Date(2026, 12, 10, 20, 43, 12, 0, time.UTC)
	want := func(sourced bool) []journalSourceReading {
		return []journalSourceReading{{Database: tsDB, Journal: tsJrnl, Sourced: sourced, Created: created}}
	}
	cases := []struct {
		name    string
		entries []*ldap.Entry
		want    []journalSourceReading
	}{
		{"source names the journal", journalBacked(tsJrnl), want(true)},
		{"no source", journalBacked(), want(false)},
		{"source compared as a DN, case and spacing aside", journalBacked("CN=Accesslog-Example-DB"), want(true)},
		{"source names another database", journalBacked("cn=accesslog-other"), want(false)},
		{"two sources", journalBacked(tsJrnl, "cn=accesslog-other"), want(false)},
		{"no accesslog overlay: not journal-backed", []*ldap.Entry{
			tsEntry(tsLogDB, map[string][]string{tsAttrSuffix: {tsJrnl}}),
			tsEntry(tsDB, map[string][]string{tsAttrSuffix: {sfxA}}),
			tsEntry(tsProv, map[string][]string{tsAttrCreate: {tsCreate}}),
		}, nil},
		{"accesslog overlay without olcAccessLogDB: the init container refuses", []*ldap.Entry{
			tsEntry(tsLogDB, map[string][]string{tsAttrSuffix: {tsJrnl}}),
			tsEntry(tsDB, map[string][]string{tsAttrSuffix: {sfxA}}),
			tsEntry(tsProv, map[string][]string{tsAttrCreate: {tsCreate}}),
			tsEntry(tsLog, map[string][]string{}),
		}, nil},
		{"journal is not a configured database: the init container refuses", []*ldap.Entry{
			tsEntry(tsDB, map[string][]string{tsAttrSuffix: {sfxA}}),
			tsEntry(tsProv, map[string][]string{tsAttrCreate: {tsCreate}}),
			tsEntry(tsLog, map[string][]string{tsAttrLogDB: {tsJrnl}}),
		}, nil},
		{"two syncprov overlays: the init container refuses", append(journalBacked(),
			tsEntry("olcOverlay={2}syncprov,"+tsDB, map[string][]string{tsAttrCreate: {tsCreate}})), nil},
		{"no syncprov overlay yet: the init container refuses", []*ldap.Entry{
			tsEntry(tsLogDB, map[string][]string{tsAttrSuffix: {tsJrnl}}),
			tsEntry(tsDB, map[string][]string{tsAttrSuffix: {sfxA}}),
			tsEntry(tsLog, map[string][]string{tsAttrLogDB: {tsJrnl}}),
		}, nil},
		{"unreadable createTimestamp is zero", append(journalBacked()[:2],
			tsEntry(tsProv, map[string][]string{}),
			tsEntry(tsLog, map[string][]string{tsAttrLogDB: {tsJrnl}})),
			[]journalSourceReading{{Database: tsDB, Journal: tsJrnl}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := readJournalSources(tc.entries)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("readJournalSources:\n got %+v\nwant %+v", got, tc.want)
			}
		})
	}
}

func TestSessionlogRestartReason(t *testing.T) {
	initDone := time.Date(2026, 12, 10, 20, 40, 0, 0, time.UTC)
	before := initDone.Add(-time.Minute)
	after := initDone.Add(3 * time.Minute)
	pod := func(read bool, init time.Time, j ...journalSourceReading) sessionlogPodState {
		return sessionlogPodState{Name: testPod0, Ready: true, Read: read, InitFinished: init, Journals: j}
	}
	unsourced := func(created time.Time) journalSourceReading {
		return journalSourceReading{Database: tsDB, Journal: tsJrnl, Created: created}
	}
	sourced := journalSourceReading{Database: tsDB, Journal: tsJrnl, Sourced: true, Created: after}
	cases := []struct {
		name string
		pod  sessionlogPodState
		want bool
	}{
		{"overlay created after the init container ran: restart", pod(true, initDone, unsourced(after)), true},
		{"one sourced, one not: restart", pod(true, initDone, sourced, unsourced(after)), true},
		{"every database sourced: no restart", pod(true, initDone, sourced), false},
		{"no journal-backed database: no restart", pod(true, initDone), false},
		{"cn=config not read this pass: no restart", pod(false, initDone, unsourced(after)), false},
		{"overlay existed when the init container ran and it still lacks the source: " +
			"a restart would not help (old init image, refusal), no restart", pod(true, initDone, unsourced(before)), false},
		{"init finish unknown: no restart", pod(true, time.Time{}, unsourced(after)), false},
		{"overlay creation unknown: no restart", pod(true, initDone, unsourced(time.Time{})), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := sessionlogRestartReason(tc.pod) != ""
			if got != tc.want {
				t.Errorf("sessionlogRestartReason = %q, want restart=%v", sessionlogRestartReason(tc.pod), tc.want)
			}
		})
	}
}

func TestPlanSessionlogRestart(t *testing.T) {
	initDone := time.Date(2026, 12, 10, 20, 40, 0, 0, time.UTC)
	needs := []journalSourceReading{{Database: tsDB, Journal: tsJrnl, Created: initDone.Add(time.Minute)}}
	fine := []journalSourceReading{{Database: tsDB, Journal: tsJrnl, Sourced: true, Created: initDone.Add(time.Minute)}}
	pod := func(name string, j []journalSourceReading) sessionlogPodState {
		return sessionlogPodState{Name: name, Ready: true, Read: true, InitFinished: initDone, Journals: j}
	}
	fleet := func() []sessionlogPodState {
		return []sessionlogPodState{pod(testPod0, needs), pod(testPod1, fine), pod(testPod2, needs)}
	}
	open := sessionlogRestartGate{Replicas: 3}
	cases := []struct {
		name        string
		pods        []sessionlogPodState
		gate        sessionlogRestartGate
		wantRestart string
		wantWaiting []string
	}{
		{"positive control: one qualifying pod, everything Ready, is deleted",
			[]sessionlogPodState{pod(testPod0, fine), pod(testPod1, needs), pod(testPod2, fine)},
			open, testPod1, []string{testPod1}},
		{"two qualify: one at a time, the first by name", fleet(), open, testPod0, []string{testPod0, testPod2}},
		{"none qualifies", []sessionlogPodState{pod(testPod0, fine), pod(testPod1, fine), pod(testPod2, fine)},
			open, "", nil},
		{"a pod not Ready: wait", func() []sessionlogPodState {
			p := fleet()
			p[1].Ready = false
			return p
		}(), open, "", []string{testPod0, testPod2}},
		{"a pod terminating: wait", func() []sessionlogPodState {
			p := fleet()
			p[1].Terminating = true
			return p
		}(), open, "", []string{testPod0, testPod2}},
		{"a pod missing: wait", fleet()[:2], open, "", []string{testPod0}},
		{"restoring: wait", fleet(), sessionlogRestartGate{Replicas: 3, Restoring: true}, "", []string{testPod0, testPod2}},
		{"rolling: wait", fleet(), sessionlogRestartGate{Replicas: 3, Rolling: true}, "", []string{testPod0, testPod2}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			restart, waiting := planSessionlogRestart(tc.pods, tc.gate)
			var names []string
			for _, w := range waiting {
				names = append(names, w.Pod)
				if w.Reason == "" {
					t.Errorf("waiting pod %s has no reason", w.Pod)
				}
			}
			if restart != tc.wantRestart || !reflect.DeepEqual(names, tc.wantWaiting) {
				t.Errorf("planSessionlogRestart = %q %v, want %q %v", restart, names, tc.wantRestart, tc.wantWaiting)
			}
		})
	}
}

func TestSessionlogStuckReason(t *testing.T) {
	initDone := time.Date(2026, 12, 10, 20, 40, 0, 0, time.UTC)
	pod := func(read bool, init time.Time, j ...journalSourceReading) sessionlogPodState {
		return sessionlogPodState{Name: testPod0, Ready: true, Read: read, InitFinished: init, Journals: j}
	}
	unsourced := func(created time.Time) journalSourceReading {
		return journalSourceReading{Database: tsDB, Journal: tsJrnl, Created: created}
	}
	sourced := journalSourceReading{Database: tsDB, Journal: tsJrnl, Sourced: true, Created: initDone.Add(-time.Hour)}
	cases := []struct {
		name string
		pod  sessionlogPodState
		want bool
	}{
		{"overlay predates the init container and lacks the source: stuck",
			pod(true, initDone, unsourced(initDone.Add(-time.Hour))), true},
		{"overlay created after the init container: a restart helps, not stuck",
			pod(true, initDone, unsourced(initDone.Add(time.Minute))), false},
		{"sourced: not stuck", pod(true, initDone, sourced), false},
		{"not read this pass: not stuck", pod(false, initDone, unsourced(initDone.Add(-time.Hour))), false},
		{"init finish unknown: not stuck", pod(true, time.Time{}, unsourced(initDone.Add(-time.Hour))), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := sessionlogStuckReason(tc.pod)
			if (got != "") != tc.want {
				t.Errorf("sessionlogStuckReason = %q, want stuck=%v", got, tc.want)
			}
		})
	}
}

func TestPlanSessionlogRestartNamesStuckPods(t *testing.T) {
	initDone := time.Date(2026, 12, 10, 20, 40, 0, 0, time.UTC)
	stuck := []journalSourceReading{{Database: tsDB, Journal: tsJrnl, Created: initDone.Add(-time.Hour)}}
	fine := []journalSourceReading{{Database: tsDB, Journal: tsJrnl, Sourced: true, Created: initDone.Add(-time.Hour)}}
	pods := []sessionlogPodState{
		{Name: testPod0, Ready: true, Read: true, InitFinished: initDone, Journals: fine},
		{Name: testPod1, Ready: true, Read: true, InitFinished: initDone, Journals: stuck},
	}
	restart, waiting := planSessionlogRestart(pods, sessionlogRestartGate{Replicas: 2})
	if restart != "" {
		t.Errorf("a stuck pod must not be restarted; got %q", restart)
	}
	if len(waiting) != 1 || waiting[0].Pod != testPod1 || !waiting[0].Stuck || waiting[0].Reason == "" {
		t.Errorf("the stuck pod must be named, marked stuck, with a reason; got %+v", waiting)
	}
}

func TestPlanSessionlogRestartWaitsForDeclaredDatabases(t *testing.T) {
	initDone := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	const otherJrnl = "cn=accesslog-example-db2"
	fresh := []journalSourceReading{{Database: tsDB, Journal: tsJrnl, Created: initDone.Add(time.Minute)}}
	pods := []sessionlogPodState{
		{Name: testPod0, Ready: true, Read: true, InitFinished: initDone, Journals: fresh},
	}
	t.Run("a declared journal is not on the pod yet: named, not restarted", func(t *testing.T) {
		restart, waiting := planSessionlogRestart(pods,
			sessionlogRestartGate{Replicas: 1, Journals: []string{tsJrnl, otherJrnl}})
		if restart != "" {
			t.Errorf("must wait for %s before restarting; restarted %q", otherJrnl, restart)
		}
		if len(waiting) != 1 || waiting[0].Pod != testPod0 ||
			!strings.Contains(waiting[0].Reason, "waiting for "+otherJrnl+" to be created") {
			t.Errorf("the pod must be named as waiting for %s; got %+v", otherJrnl, waiting)
		}
	})
	t.Run("every declared journal is on the pod: restarted (positive control)", func(t *testing.T) {
		restart, _ := planSessionlogRestart(pods,
			sessionlogRestartGate{Replicas: 1, Journals: []string{"CN=Accesslog-Example-DB"}})
		if restart != testPod0 {
			t.Errorf("all declared journals present (DN-equal) must restart %s; got %q", testPod0, restart)
		}
	})
}

func TestDeclaredJournals(t *testing.T) {
	off := false
	now := metav1.Now()
	db := func(name, cluster string, mutate func(*ldapv1alpha1.SlapdDatabase)) ldapv1alpha1.SlapdDatabase {
		d := ldapv1alpha1.SlapdDatabase{Name: name}
		d.Spec.ClusterRef = cluster
		if mutate != nil {
			mutate(&d)
		}
		return d
	}
	dbs := []ldapv1alpha1.SlapdDatabase{
		db("b", tsCluster, nil),
		db("a", tsCluster, nil),
		db("other", "elsewhere", nil),
		db("plain", tsCluster, func(d *ldapv1alpha1.SlapdDatabase) { d.Spec.Replication.DeltaSync = &off }),
		db("excluded", tsCluster, func(d *ldapv1alpha1.SlapdDatabase) { d.Spec.Replication.Enabled = &off }),
		db("going", tsCluster, func(d *ldapv1alpha1.SlapdDatabase) {
			d.DeletionTimestamp = &now
			d.Finalizers = []string{"x"}
		}),
	}
	sc := func(enabled bool, mode string) *ldapv1alpha1.SlapdCluster {
		c := &ldapv1alpha1.SlapdCluster{}
		c.Name = tsCluster
		c.Spec.Replication.Enabled = enabled
		c.Spec.Replication.Mode = mode
		return c
	}
	cases := []struct {
		name string
		sc   *ldapv1alpha1.SlapdCluster
		want []string
	}{
		{"replicated peer cluster: its delta-sync databases, sorted",
			sc(true, ""), []string{ldapv1alpha1.AccesslogSuffix("a"), ldapv1alpha1.AccesslogSuffix("b")}},
		{"replication off: none", sc(false, ""), nil},
		{"consumer-only: none", sc(true, "consumer-only"), nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := declaredJournals(dbs, tc.sc); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("declaredJournals = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAuthorshipHeldPods(t *testing.T) {
	db := func(name, cluster string, held ...string) ldapv1alpha1.SlapdDatabase {
		d := ldapv1alpha1.SlapdDatabase{Name: name}
		d.Spec.ClusterRef = cluster
		for _, p := range held {
			d.Status.AuthorshipHolds = append(d.Status.AuthorshipHolds, ldapv1alpha1.AuthorshipHold{Pod: p})
		}
		return d
	}
	sc := &ldapv1alpha1.SlapdCluster{}
	sc.Name = tsCluster
	dbs := []ldapv1alpha1.SlapdDatabase{
		db("a", tsCluster, testPod0),
		db("b", tsCluster, testPod0, testPod2),
		db("c", "elsewhere", testPod1),
		db("d", tsCluster),
	}
	want := map[string]bool{testPod0: true, testPod2: true}
	if got := authorshipHeldPods(dbs, sc); !reflect.DeepEqual(got, want) {
		t.Errorf("authorshipHeldPods = %v, want %v", got, want)
	}
}

func TestPlanSessionlogRestartWaitsForAuthorshipRelease(t *testing.T) {
	initDone := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	fresh := []journalSourceReading{{Database: tsDB, Journal: tsJrnl, Created: initDone.Add(time.Minute)}}
	pods := []sessionlogPodState{
		{Name: testPod0, Ready: true, Read: true, InitFinished: initDone, Journals: fresh},
	}
	t.Run("a held pod is named, not restarted", func(t *testing.T) {
		restart, waiting := planSessionlogRestart(pods, sessionlogRestartGate{
			Replicas: 1, Journals: []string{tsJrnl}, AuthorshipHeld: map[string]bool{testPod0: true}})
		if restart != "" {
			t.Errorf("a pod under an authorship hold must wait for its release; restarted %q", restart)
		}
		if len(waiting) != 1 || waiting[0].Pod != testPod0 ||
			!strings.Contains(waiting[0].Reason, "waiting for its authorship hold to be released") {
			t.Errorf("the held pod must be named as waiting for the release; got %+v", waiting)
		}
	})
	t.Run("another pod's hold does not stop this one (positive control)", func(t *testing.T) {
		restart, _ := planSessionlogRestart(pods, sessionlogRestartGate{
			Replicas: 1, Journals: []string{tsJrnl}, AuthorshipHeld: map[string]bool{testPod1: true}})
		if restart != testPod0 {
			t.Errorf("only the held pod waits; want %s restarted, got %q", testPod0, restart)
		}
	})
}

func TestReadJournalSourcesReadsTheHold(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  bool
	}{{"TRUE", true}, {"FALSE", false}, {"", false}} {
		t.Run("olcReadOnly="+tc.value, func(t *testing.T) {
			entries := journalBacked(tsJrnl)
			for _, e := range entries {
				if e.DN == tsDB && tc.value != "" {
					e.Attributes = append(e.Attributes, ldap.NewEntryAttribute("olcReadOnly", []string{tc.value}))
				}
			}
			got := readJournalSources(entries)
			if len(got) != 1 || got[0].ReadOnly != tc.want {
				t.Errorf("readJournalSources = %+v, want one reading with ReadOnly=%v", got, tc.want)
			}
		})
	}
}

func TestPlanSessionlogRestartWaitsForAHoldStatusHasNotShown(t *testing.T) {
	initDone := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	held := []journalSourceReading{{Database: tsDB, Journal: tsJrnl, ReadOnly: true, Created: initDone.Add(time.Minute)}}
	pods := []sessionlogPodState{
		{Name: testPod0, Ready: true, Read: true, InitFinished: initDone, Journals: held},
	}
	restart, waiting := planSessionlogRestart(pods, sessionlogRestartGate{Replicas: 1, Journals: []string{tsJrnl}})
	if restart != "" {
		t.Errorf("a pod whose database reads olcReadOnly TRUE is held, status or not; restarted %q", restart)
	}
	if len(waiting) != 1 || !strings.Contains(waiting[0].Reason, "waiting for its authorship hold") {
		t.Errorf("the held pod must be named as waiting for the release; got %+v", waiting)
	}
}
