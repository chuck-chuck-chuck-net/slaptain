package controller

import (
	"reflect"
	"testing"
	"time"

	ldap "github.com/go-ldap/ldap/v3"
)

const (
	tsDB     = "olcDatabase={3}mdb,cn=config"
	tsLogDB  = "olcDatabase={2}mdb,cn=config"
	tsProv   = "olcOverlay={0}syncprov," + tsDB
	tsLog    = "olcOverlay={1}accesslog," + tsDB
	tsJrnl   = "cn=accesslog-example-db"
	tsCreate = "20261210204312Z"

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
