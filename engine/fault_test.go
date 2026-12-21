// SPDX-FileCopyrightText: 2026 Latere AI
// SPDX-License-Identifier: Apache-2.0

package engine_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"latere.ai/x/limen"
	"latere.ai/x/limen/engine"
	"latere.ai/x/limen/engine/store"
)

var errStore = errors.New("store: down")

// faulty fails the named method from its nth call on, and otherwise passes
// through to a memory store.
type faulty struct {
	*store.Memory
	fail  string
	after int
	// mu guards calls: the engine's background fitters call the store from
	// their own goroutines.
	mu    sync.Mutex
	calls map[string]int
}

func newFaulty(fail string, after int) *faulty {
	return &faulty{Memory: store.NewMemory(), fail: fail, after: after, calls: map[string]int{}}
}

func (f *faulty) hit(name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls[name]++
	if name == f.fail && f.calls[name] > f.after {
		return errStore
	}
	return nil
}

func (f *faulty) called(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[name]
}

func (f *faulty) Case(ctx context.Context, k limen.Key) (store.Case, bool, error) {
	if err := f.hit("Case"); err != nil {
		return store.Case{}, false, err
	}
	return f.Memory.Case(ctx, k)
}

func (f *faulty) Put(ctx context.Context, c store.Case) error {
	if err := f.hit("Put"); err != nil {
		return err
	}
	return f.Memory.Put(ctx, c)
}

func (f *faulty) NextT(ctx context.Context, org, subject string) (int64, error) {
	if err := f.hit("NextT"); err != nil {
		return 0, err
	}
	return f.Memory.NextT(ctx, org, subject)
}

func (f *faulty) Cases(ctx context.Context, org, subject string) ([]store.Case, error) {
	if err := f.hit("Cases"); err != nil {
		return nil, err
	}
	return f.Memory.Cases(ctx, org, subject)
}

func (f *faulty) Profile(ctx context.Context, s limen.Scope) (limen.Profile, bool, error) {
	if err := f.hit("Profile"); err != nil {
		return limen.Profile{}, false, err
	}
	return f.Memory.Profile(ctx, s)
}

func (f *faulty) PutProfile(ctx context.Context, p limen.Profile) error {
	if err := f.hit("PutProfile"); err != nil {
		return err
	}
	return f.Memory.PutProfile(ctx, p)
}

func (f *faulty) Snapshot(ctx context.Context, org, subject, version string) ([]byte, bool, error) {
	if err := f.hit("Snapshot"); err != nil {
		return nil, false, err
	}
	return f.Memory.Snapshot(ctx, org, subject, version)
}

func (f *faulty) PutSnapshot(ctx context.Context, org, subject, version string, b []byte) error {
	if err := f.hit("PutSnapshot"); err != nil {
		return err
	}
	return f.Memory.PutSnapshot(ctx, org, subject, version, b)
}

func (f *faulty) DeleteProfile(ctx context.Context, s limen.Scope) error {
	if err := f.hit("DeleteProfile"); err != nil {
		return err
	}
	return f.Memory.DeleteProfile(ctx, s)
}

func (f *faulty) Subjects(ctx context.Context, org string) ([]string, error) {
	if err := f.hit("Subjects"); err != nil {
		return nil, err
	}
	return f.Memory.Subjects(ctx, org)
}

func (f *faulty) WeekReport(ctx context.Context, org string, from time.Time) (limen.WeekReport, bool, error) {
	if err := f.hit("WeekReport"); err != nil {
		return limen.WeekReport{}, false, err
	}
	return f.Memory.WeekReport(ctx, org, from)
}

func (f *faulty) PutWeekReport(ctx context.Context, org string, w limen.WeekReport) error {
	if err := f.hit("PutWeekReport"); err != nil {
		return err
	}
	return f.Memory.PutWeekReport(ctx, org, w)
}

// Every store failure reaches the caller as an error, never as a verdict.
func TestStoreFailuresSurface(t *testing.T) {
	a := bash("s", "a", "go test ./...")
	ask := limen.Decision{Key: a.Key, Verdict: limen.Ask, ReviewProbability: 1, Source: "m"}
	withAction := ask
	withAction.Action = &a
	steps := map[string]func(e *engine.Engine) error{
		"predict": func(e *engine.Engine) error { _, err := e.Predict(ctx, a); return err },
		"record": func(e *engine.Engine) error {
			return e.Record(ctx, withAction)
		},
		"answer": func(e *engine.Engine) error { return e.Answer(ctx, limen.Answer{Key: a.Key, Approve: true}) },
		"cases": func(e *engine.Engine) error {
			_, err := e.Cases(ctx, limen.CaseQuery{Org: "o", Subject: "s"})
			return err
		},
		"reliability": func(e *engine.Engine) error {
			_, err := e.Reliability(ctx, limen.ReliabilityQuery{Org: "o", Subject: "s", Of: limen.OfApplied, From: time.Unix(0, 0), To: time.Now().Add(time.Hour)})
			return err
		},
		"profile": func(e *engine.Engine) error { _, err := e.Profile(ctx, limen.Scope{Org: "o"}); return err },
		"put profile": func(e *engine.Engine) error {
			_, err := e.PutProfile(ctx, limen.Profile{Org: "o", Costs: limen.DefaultCosts})
			return err
		},
		"own profile": func(e *engine.Engine) error {
			_, err := e.Profile(ctx, limen.Scope{Org: "o", Subject: "s"})
			return err
		},
		"delete profile": func(e *engine.Engine) error { return e.DeleteProfile(ctx, limen.Scope{Org: "o"}) },
		"forget":         func(e *engine.Engine) error { return e.Forget(ctx, "o", "s") },
	}
	for _, method := range []string{"Case", "Put", "NextT", "Cases", "Profile", "PutProfile", "Snapshot", "DeleteProfile"} {
		for name, step := range steps {
			f := newFaulty(method, 0)
			e := engine.New(engine.Options{Store: f, Inline: 1})
			err := step(e)
			e.Close()
			if f.called(method) > 0 && !errors.Is(err, errStore) {
				t.Errorf("%s failing, %s: %v", method, name, err)
			}
		}
	}
}

// A failed fit keeps the last model serving, and a failed snapshot write
// fails the fit that the caller asked for.
func TestFitFailures(t *testing.T) {
	f := newFaulty("PutSnapshot", 0)
	e := engine.New(engine.Options{Store: f, Inline: 1})
	defer e.Close()
	a := bash("s", "a", "go test ./...")
	if _, err := e.Predict(ctx, a); err != nil {
		t.Fatal(err)
	}
	if err := e.Record(ctx, limen.Decision{Key: a.Key, Verdict: limen.Ask, ReviewProbability: 1, Source: "m"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Answer(ctx, limen.Answer{Key: a.Key, Approve: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Predict(ctx, bash("s", "b", "go test ./...")); !errors.Is(err, errStore) {
		t.Errorf("an inline fit that cannot store its snapshot: %v", err)
	}

	bg := engine.New(engine.Options{Store: newFaulty("PutSnapshot", 0), Debounce: time.Millisecond})
	defer bg.Close()
	train(t, bg, "s", 3)
	time.Sleep(50 * time.Millisecond)
	if err := bg.Flush(ctx); !errors.Is(err, errStore) {
		t.Errorf("flush with a failing snapshot store: %v", err)
	}
	if _, err := bg.Predict(ctx, bash("s", "z", "ls")); err != nil {
		t.Errorf("the last model stopped serving: %v", err)
	}
}

// A damaged snapshot fails loudly rather than predicting.
func TestDamagedSnapshot(t *testing.T) {
	st := store.NewMemory()
	if err := st.PutSnapshot(ctx, "o", "s", engine.Version, []byte("not a snapshot")); err != nil {
		t.Fatal(err)
	}
	e := engine.New(engine.Options{Store: st, Inline: 1})
	defer e.Close()
	if _, err := e.Predict(ctx, bash("s", "a", "ls")); err == nil {
		t.Error("predicted from a damaged snapshot")
	}
}

// A case featurized by another featurizer version is featurized again from
// its stored action when the model trains.
func TestRefeaturizes(t *testing.T) {
	st := store.NewMemory()
	for i := range 10 {
		a := bash("s", fmt.Sprintf("old-%d", i), "go test ./...")
		a.Input = nil
		c := store.Case{T: int64(i), ReceivedAt: time.Now(), Action: a, Featurizer: "features/0", A: []float64{1}, C: []float64{1},
			Decision: &limen.Decision{Key: a.Key, Verdict: limen.Ask, ReviewProbability: 1, Source: "m"},
			Answers:  []limen.RecordedAnswer{{Approve: true, Review: true}}}
		if err := st.Put(ctx, c); err != nil {
			t.Fatal(err)
		}
		if _, err := st.NextT(ctx, "o", "s"); err != nil {
			t.Fatal(err)
		}
	}
	e := engine.New(engine.Options{Store: st, Inline: 1})
	defer e.Close()
	p, err := e.Predict(ctx, bash("s", "new", "go test ./..."))
	if err != nil {
		t.Fatal(err)
	}
	if p.Approve <= 0.5 {
		t.Errorf("old cases did not train after re-featurizing: %+v", p)
	}
}

func TestQueryValidation(t *testing.T) {
	e := engine.New(engine.Options{})
	defer e.Close()
	c, cancel := context.WithCancel(ctx)
	cancel()
	a := bash("s", "a", "ls")
	canceled := []error{
		func() error { _, err := e.Predict(c, a); return err }(),
		e.Record(c, limen.Decision{}),
		e.Answer(c, limen.Answer{}),
		func() error { _, err := e.Cases(c, limen.CaseQuery{}); return err }(),
		func() error { _, err := e.Reliability(c, limen.ReliabilityQuery{}); return err }(),
		func() error { _, err := e.Profile(c, limen.Scope{}); return err }(),
		func() error { _, err := e.PutProfile(c, limen.Profile{}); return err }(),
		e.Forget(c, "o", "s"),
		e.DeleteProfile(c, limen.Scope{Org: "o"}),
		func() error { _, err := e.Report(c, limen.ReportQuery{}); return err }(),
	}
	for i, err := range canceled {
		if !errors.Is(err, context.Canceled) {
			t.Errorf("call %d under a canceled context: %v", i, err)
		}
	}
	if _, err := e.Cases(ctx, limen.CaseQuery{Org: "o", Subject: "s", Cursor: "x"}); limen.CodeOf(err) != limen.CodeInvalidQuery {
		t.Errorf("bad cursor: %v", err)
	}
	if _, err := e.Profile(ctx, limen.Scope{}); limen.CodeOf(err) != limen.CodeInvalidQuery {
		t.Errorf("profile with no org: %v", err)
	}
	if err := e.DeleteProfile(ctx, limen.Scope{Org: "o", Agent: "x", Subject: "s"}); limen.CodeOf(err) != limen.CodeInvalidQuery {
		t.Errorf("removing a person's scope with an agent: %v", err)
	}
	if _, err := e.Report(ctx, limen.ReportQuery{Org: "o"}); limen.CodeOf(err) != limen.CodeInvalidQuery {
		t.Errorf("a report with no weeks: %v", err)
	}
	if _, err := e.PutProfile(ctx, limen.Profile{Org: "o", Costs: limen.Costs{FalseAllow: 1.5, FalseBlock: 100, Ask: 1}}); limen.CodeOf(err) != limen.CodeAskTooCostly {
		t.Errorf("costs that decide on no evidence: %v", err)
	}
	if err := e.Record(ctx, limen.Decision{Key: a.Key, Verdict: limen.Ask, ReviewProbability: 1, Source: "m"}); limen.CodeOf(err) != limen.CodeInvalidDecision {
		t.Errorf("a decision with no prediction and no action: %v", err)
	}
	other := a
	other.Name = "write"
	if _, err := e.Predict(ctx, a); err != nil {
		t.Fatal(err)
	}
	if err := e.Record(ctx, limen.Decision{Key: a.Key, Verdict: limen.Ask, ReviewProbability: 1, Source: "m", Action: &other}); limen.CodeOf(err) != limen.CodeActionConflict {
		t.Errorf("a decision carrying a different action: %v", err)
	}
}

// Cases pages by ordinal and filters by action id and by pending.
func TestCasesPaging(t *testing.T) {
	e := engine.New(engine.Options{Inline: 100})
	defer e.Close()
	for i := range 7 {
		a := bash("s", fmt.Sprintf("p-%d", i), "ls")
		if _, err := e.Predict(ctx, a); err != nil {
			t.Fatal(err)
		}
		v := limen.Ask
		if i%2 == 0 {
			v = limen.Allow
		}
		prob := 1.0
		if v == limen.Allow {
			prob = 0
		}
		if err := e.Record(ctx, limen.Decision{Key: a.Key, Verdict: v, ReviewProbability: prob, Source: "m"}); err != nil {
			t.Fatal(err)
		}
	}
	var seen int
	cursor := ""
	for {
		page, err := e.Cases(ctx, limen.CaseQuery{Org: "o", Subject: "s", Cursor: cursor, Limit: 3})
		if err != nil {
			t.Fatal(err)
		}
		seen += len(page.Entries)
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	if seen != 7 {
		t.Errorf("paged through %d cases, want 7", seen)
	}
	pending, err := e.Cases(ctx, limen.CaseQuery{Org: "o", Subject: "s", Pending: true})
	if err != nil || len(pending.Entries) != 3 {
		t.Errorf("pending %d, %v; want the 3 asks", len(pending.Entries), err)
	}
	one, err := e.Cases(ctx, limen.CaseQuery{Org: "o", Subject: "s", ActionID: "p-4"})
	if err != nil || len(one.Entries) != 1 || one.Entries[0].Action.Input != nil {
		t.Errorf("one case %+v, %v", one, err)
	}
}

// A kept replay reads a person's history a fixed number of times, however
// many records it keeps, and still reads each record against the ones before
// it: the second approved action on one target is a repeat.
func TestReplayReadsTheHistoryOnce(t *testing.T) {
	reads := func(n int) int {
		f := newFaulty("", 0)
		e := engine.New(engine.Options{Store: f, Inline: 1})
		defer func() { _ = e.Close() }()
		var rs []limen.ReplayRecord
		for i := range n {
			a := bash(fmt.Sprintf("person-%d", i%2), fmt.Sprintf("r-%d", i), "ls")
			a.Target = &limen.Target{Kind: "repo", ID: "x"}
			rs = append(rs, limen.ReplayRecord{At: time.Date(2026, 9, 1, 0, i, 0, 0, time.UTC), Action: a,
				Verdict: limen.Ask, ReviewProbability: 1, Source: "manual", Approve: new(true)})
		}
		if _, err := e.Replay(ctx, recs(rs), limen.ReplayOptions{Keep: true}); err != nil {
			t.Fatal(err)
		}
		calls := f.called("Cases")
		cs, err := f.Memory.Cases(ctx, "o", "person-0")
		if err != nil {
			t.Fatal(err)
		}
		for i, c := range cs {
			if want := map[bool]string{true: limen.ContactFirst, false: limen.ContactRepeat}[i == 0]; c.Scope.Contact != want {
				t.Errorf("case %d of %d has contact %q, want %q", i, len(cs), c.Scope.Contact, want)
			}
		}
		return calls
	}
	if few, many := reads(6), reads(40); few != many {
		t.Errorf("a kept replay of 6 records reads the history %d times, and one of 40 records %d times", few, many)
	}
}

// Profiles are copied into a replay's scratch engine, so its suggestions
// use the organization's costs.
func TestReplayUsesProfiles(t *testing.T) {
	e := engine.New(engine.Options{})
	defer e.Close()
	if _, err := e.PutProfile(ctx, limen.Profile{Org: "o", Kind: "tool", Costs: limen.Costs{FalseAllow: 3, FalseBlock: 3, Ask: 1}, AuditRate: 0.1}); err != nil {
		t.Fatal(err)
	}
	r := limen.ReplayRecord{At: time.Now(), Action: bash("s", "a", "ls"), Verdict: limen.Allow, ReviewProbability: 0.1, Source: "m"}
	rep, err := e.Replay(ctx, recs([]limen.ReplayRecord{r}), limen.ReplayOptions{})
	if err != nil || rep.Would[limen.Ask] != 1 {
		t.Errorf("%+v, %v", rep, err)
	}
	if rep.FalseAllow.Value != nil {
		t.Errorf("an unanswered history estimated %+v", rep.FalseAllow)
	}
}
