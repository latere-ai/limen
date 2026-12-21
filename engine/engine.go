// SPDX-FileCopyrightText: 2026 Latere AI
// SPDX-License-Identifier: Apache-2.0

// Package engine is Limen's service: the predictor, the ledger and the
// administration of the contract in latere.ai/x/limen, over a [store.Store].
//
// A prediction featurizes the action and reads its scope
// (engine/featurize), reads the subject's fitted model, and suggests the
// verdict the effective cost profile's thresholds give the approval
// probability, held to the cover rule (spec 011): an allow stays an ask
// until approvals of the subject cover the action, which a prediction
// reads from the subject's cases with latere.ai/x/limen/estimate. It
// never fits: a model
// is an immutable [gp.Posterior] read through an atomic pointer, refitted off
// the hot path when answers arrive, either by background fitters after a
// debounce (the default) or, for a replay, inline once enough answers are
// waiting. Fitted states are kept in the store, so a restarted engine loads
// a model rather than refitting it.
//
// The time a model sees is the case's ordinal in its subject's history, not
// the wall clock: the research's forgetting scale counts decisions
// (spec 004). Wall-clock receive times serve report windows only.
package engine

import (
	"bytes"
	"cmp"
	"context"
	"encoding/gob"
	"errors"
	"fmt"
	"iter"
	"math"
	"runtime"
	"strconv"
	"sync"
	"time"

	"latere.ai/x/limen"
	"latere.ai/x/limen/engine/featurize"
	"latere.ai/x/limen/engine/gp"
	"latere.ai/x/limen/engine/kernel"
	"latere.ai/x/limen/engine/store"
	"latere.ai/x/limen/estimate"
	"latere.ai/x/limen/internal/keep"
)

// MaxSubjectsPerOrg is the most people one organization may have in an
// engine unless [Options.MaxSubjects] says otherwise. A person is a subject
// with a case, or with a profile of their own, in the organization. It is
// the engine's limit, not the contract's: a hosted installation sets its own,
// and the contract only says that a request over it fails with
// [limen.CodeQuotaExceeded].
const MaxSubjectsPerOrg = 10000

// Options configure an [Engine]. The zero value is a working engine over a
// fresh in-memory store with background fitting.
type Options struct {
	// Store keeps the ledger, the profiles and the fitted models; nil is a
	// fresh [store.Memory].
	Store store.Store
	// Model is the model version the engine serves, the source of each of
	// its predictions: [Learned1], the default when empty, or [Learned2].
	// The engine reads and writes the snapshots of this version only, so
	// the snapshots of another version stay in the store for an engine
	// that serves it. A model the package does not know panics; read it
	// with [ParseModel].
	Model Model
	// Clock stamps receive and answer times; nil is time.Now.
	Clock func() time.Time
	// Inline, when positive, fits a model in the caller's goroutine once it
	// has that many answers it was not fitted on, before predicting, and
	// starts no background fitter. A replay uses it, so each prediction sees
	// the answers before it, as the research's simulation refitted every
	// eight. Zero fits in the background.
	Inline int
	// Workers is the number of background fitters; zero is half the
	// processors, at least one.
	Workers int
	// Debounce gathers answers arriving together into one fit; zero is one
	// second.
	Debounce time.Duration
	// MaxLabels caps a model's training set at the most recent answered
	// cases; zero is the spec's 512.
	MaxLabels int
	// CacheBytes bounds the fitted models held in memory; zero is 1 GiB. An
	// evicted model is loaded from the store on its next prediction.
	CacheBytes int64
	// MinWeight and MinSessions are the settings of the cover rule for
	// the installation: an allow the thresholds give stays an ask until the
	// person's covering approvals have MinWeight in total from MinSessions
	// sessions, in each family of the action. A cost profile can make them
	// greater. Zero is the contract's value, [limen.MinWeight] and
	// [limen.MinSessions]; a negative value turns a setting off.
	MinWeight   int
	MinSessions int
	// AnswerFloor and AnswerFatigue are the settings of weights/1: an
	// approval faster than the floor, or with the fatigue count of reviews
	// or more before it in its session, has weight 0 when its details were
	// not opened. Zero is [limen.AnswerFloor] and [limen.AnswerFatigue]; a
	// negative value turns a rule off.
	AnswerFloor   time.Duration
	AnswerFatigue int
	// MaxSubjects is the most people one organization may have: a request
	// that would add one more fails with [limen.CodeQuotaExceeded], and the
	// people already there are served as before. Zero is
	// [MaxSubjectsPerOrg]; a negative value turns the limit off.
	MaxSubjects int
}

type subjectKey struct{ org, subject string }

// Engine implements [limen.Service].
type Engine struct {
	st      store.Store
	clock   func() time.Time
	ver     version
	kern    kernel.Additive
	opts    gp.Options
	inline  int
	debounc time.Duration
	// minWeight and minSessions are the installation's settings of the
	// cover rule, zero for a setting that is off, and policy is weights/1.
	minWeight, minSessions int
	policy                 estimate.Policy

	locksMu sync.Mutex
	locks   map[subjectKey]*refLock
	// writes holds each subject's snapshot-write guard (see [writeGuard]).
	writes map[subjectKey]*writeGuard
	// reports serializes the reports of one organization, so two first
	// reads of a closed week keep one entry.
	reports map[string]*refLock

	models *cache
	// people holds the count of each organization's people against the cap.
	people *people

	work    chan subjectKey
	stop    chan struct{}
	wg      sync.WaitGroup
	closeMu sync.Once
}

var _ limen.Service = (*Engine)(nil)

// New returns an engine. Call [Engine.Close] to stop its fitters.
func New(o Options) *Engine {
	e := build(o)
	if e.inline <= 0 {
		workers := cmp.Or(o.Workers, max(1, runtime.GOMAXPROCS(0)/2))
		e.work = make(chan subjectKey, 1024)
		for range workers {
			e.wg.Add(1)
			go e.fitter()
		}
	}
	return e
}

// build is an engine with no fitter running: an inline engine is complete,
// and New starts the fitters of a background one.
func build(o Options) *Engine {
	e := &Engine{
		st:      o.Store,
		clock:   o.Clock,
		ver:     versionOf(o.Model),
		kern:    kernel.DefaultAdditive(),
		opts:    gp.Options{MaxLabels: cmp.Or(o.MaxLabels, gp.DefaultMaxLabels)},
		inline:  o.Inline,
		debounc: cmp.Or(o.Debounce, time.Second),
		locks:   map[subjectKey]*refLock{},
		writes:  map[subjectKey]*writeGuard{},
		reports: map[string]*refLock{},
		models:  newCache(cmp.Or(o.CacheBytes, 1<<30)),
		stop:    make(chan struct{}),

		minWeight:   keep.SettingOf(o.MinWeight, limen.MinWeight),
		minSessions: keep.SettingOf(o.MinSessions, limen.MinSessions),
		policy: estimate.Policy{
			Floor:   keep.SettingOf(o.AnswerFloor, limen.AnswerFloor),
			Fatigue: keep.SettingOf(o.AnswerFatigue, limen.AnswerFatigue),
		},
	}
	if e.st == nil {
		e.st = store.NewMemory()
	}
	e.people = newPeople(e.st, subjectCap(o.MaxSubjects))
	if e.clock == nil {
		e.clock = time.Now
	}
	return e
}

// subjectCap is the cap on the people of an organization an option sets:
// zero is the default, a negative value is no cap (stored as 0).
func subjectCap(n int) int {
	switch {
	case n < 0:
		return 0
	case n == 0:
		return MaxSubjectsPerOrg
	}
	return n
}

// Model is the model version the engine serves.
func (e *Engine) Model() Model { return e.ver.model }

// Close stops the background fitters and waits for a fit in flight. It does
// not close the store, which the caller opened.
func (e *Engine) Close() error {
	e.closeMu.Do(func() { close(e.stop) })
	e.wg.Wait()
	return nil
}

// writeGuard orders a subject's snapshot writes against its Forget. A fit
// holds mu for the check of forgets and the write that follows it, and Forget
// holds it while it counts itself and removes the subject. mu is a leaf: no
// other lock is taken while it is held, and the subject's lock may be held
// when it is taken. It is separate from the subject's lock so that a fit
// holding its own fit lock can take it without inverting the order of the
// two.
type writeGuard struct {
	mu      sync.Mutex
	forgets uint64 // Forgets of the subject so far
}

func (e *Engine) writeGuard(k subjectKey) *writeGuard {
	e.locksMu.Lock()
	defer e.locksMu.Unlock()
	g, ok := e.writes[k]
	if !ok {
		g = &writeGuard{}
		e.writes[k] = g
	}
	return g
}

// refLock is a mutex with the number of callers that hold it or wait for
// it. The count is read and written under [Engine.locksMu], and the entry
// leaves its map when the count reaches zero, so a lock in use is never
// replaced and a name nobody uses is not kept.
type refLock struct {
	mu   sync.Mutex
	refs int
}

// lockIn takes the lock of k in m, creating its entry, and returns the
// function that releases it.
func lockIn[K comparable](e *Engine, m map[K]*refLock, k K) func() {
	e.locksMu.Lock()
	l, ok := m[k]
	if !ok {
		l = &refLock{}
		m[k] = l
	}
	l.refs++
	e.locksMu.Unlock()
	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		e.locksMu.Lock()
		if l.refs--; l.refs == 0 {
			delete(m, k)
		}
		e.locksMu.Unlock()
	}
}

func (e *Engine) lock(org, subject string) func() {
	return lockIn(e, e.locks, subjectKey{org, subject})
}

func conflict(k limen.Key) error {
	return &limen.Error{Code: limen.CodeActionConflict, Fields: []string{"action_id"},
		Detail: fmt.Sprintf("action %s for %s in %s was first recorded as a different action", k.ActionID, k.Subject, k.Org)}
}

func alreadyDecided(k limen.Key, v limen.Verdict) error {
	return &limen.Error{Code: limen.CodeAlreadyDecided, Fields: []string{"action_id"},
		Detail: fmt.Sprintf("action %s for %s in %s is already decided %s", k.ActionID, k.Subject, k.Org, v)}
}

// newCase assigns the case its ordinal and receive time, featurizes the
// action and reads its scope, the one moment its input is read. approved
// are the targets of the subject's approved cases, which give its contact.
func (e *Engine) newCase(ctx context.Context, a limen.Action, dg string, at time.Time, approved []*limen.Target) (store.Case, error) {
	t, err := e.st.NextT(ctx, a.Org, a.Subject)
	if err != nil {
		return store.Case{}, err
	}
	f := featurize.Of(a)
	rd := featurize.Read(a, featurize.Contact(a.Target, approved))
	a.Input = nil
	return store.Case{T: t, ReceivedAt: at, Digest: dg, Action: a, Featurizer: featurize.Version, A: f.A, C: f.C,
		Label: rd.Label, Labels: featurize.LabelsVersion, Scope: &rd.Scope, Families: rd.Families}, nil
}

// Predict implements [limen.Predictor].
func (e *Engine) Predict(ctx context.Context, a limen.Action) (limen.Prediction, error) {
	return e.predictAt(ctx, a, e.clock())
}

func (e *Engine) predictAt(ctx context.Context, a limen.Action, at time.Time) (_ limen.Prediction, rerr error) {
	if err := ctx.Err(); err != nil {
		return limen.Prediction{}, err
	}
	if err := a.Validate(); err != nil {
		return limen.Prediction{}, err
	}
	dg, err := keep.Digest(a)
	if err != nil {
		return limen.Prediction{}, err
	}
	defer e.lock(a.Org, a.Subject)()
	c, ok, err := e.st.Case(ctx, a.Key)
	if err != nil {
		return limen.Prediction{}, err
	}
	switch {
	case ok && c.Digest != dg:
		return limen.Prediction{}, conflict(a.Key)
	case ok && c.Prediction != nil:
		return *c.Prediction, nil
	}
	// A case for a person the organization does not hold yet takes a place
	// among its people, or fails when none is left. The place goes back if
	// the prediction then fails.
	if !ok {
		added, err := e.people.admit(ctx, a.Org, a.Subject)
		if err != nil {
			return limen.Prediction{}, err
		}
		defer func() {
			if rerr != nil {
				e.people.release(a.Org, a.Subject, added)
			}
		}()
	}
	// The cover rule reads the subject's cases from the ledger the model
	// keeps; a model that cannot be loaded is an error, which the decision
	// point's FailClosed turns into an ask.
	m, err := e.model(ctx, subjectKey{a.Org, a.Subject})
	if err != nil {
		return limen.Prediction{}, err
	}
	if !ok {
		if c, err = e.newCase(ctx, a, dg, at, m.ledger.approved()); err != nil {
			return limen.Prediction{}, err
		}
	}
	prof, err := e.effective(ctx, limen.ScopeOf(a), a.Subject)
	if err != nil {
		return limen.Prediction{}, err
	}
	post := m.post.Load()
	pr := post.Predict(e.ver.point(c, c.T))
	er := evidenceRatio(pr.Var, post.Kernel().Var())
	s, fams := reach(c)
	recs := m.ledger.recs
	j := estimate.Judge(pr.Approve, er, prof.Thresholds, fams, s, recs, e.policy.Weigh(recs), e.settings(prof))
	p := limen.Prediction{
		Key:           a.Key,
		Verdict:       j.Verdict,
		Approve:       pr.Approve,
		Uncertainty:   math.Sqrt(pr.Var),
		EvidenceRatio: er,
		AskKind:       j.Kind,
		Thresholds:    prof.Thresholds,
		Profile:       prof.Scope,
		AuditRate:     prof.AuditRate,
		Source:        string(e.ver.model),
		Reason:        reason(pr.Approve, prof.Thresholds, answeredCases(recs), j, label(c)),
		Scope:         s,
		Cover:         j.Cover,
	}
	c.Prediction = &p
	by := post.answers
	c.PredictedBy = &by
	if err := e.st.Put(ctx, c); err != nil {
		return limen.Prediction{}, err
	}
	m.ledger.put(c)
	return p, nil
}

// reason is the sentence of a verdict for the person who reads the
// record. An allow and a block state their probability, because nobody is
// asked about them. An ask states none and no direction, because the
// person reads it when Limen asks (spec 011). answers counts the person's
// answered cases, which a model that has not fitted them yet, after a
// switch of the version, does not.
func reason(approve float64, t limen.Thresholds, answers int, j estimate.Judged, label string) string {
	d := digits(approve, t.AllowAbove, t.BlockBelow)
	switch {
	case j.Verdict == limen.Allow:
		return fmt.Sprintf("The approval probability is %.*f, above the allow threshold (%.*f). Limen suggests allow.",
			d, approve, d, t.AllowAbove)
	case j.Verdict == limen.Block:
		return fmt.Sprintf("The approval probability is %.*f, below the block threshold (%.*f). Limen suggests block.",
			d, approve, d, t.BlockBelow)
	case answers == 0 && j.Kind == limen.AskUnsure:
		return "Limen has no answers from this person yet. It suggests ask."
	}
	return estimate.AskReason(j.Kind, label, j.Cover)
}

// digits is the number of decimals, two or more, at which p and every
// threshold print in the order they have, so a reason never reads "0.90,
// above the allow threshold (0.90)".
func digits(p float64, thresholds ...float64) int {
	const most = 6
	for d := 2; d < most; d++ {
		rp, kept := rounded(p, d), true
		for _, t := range thresholds {
			kept = kept && cmp.Compare(p, t) == cmp.Compare(rp, rounded(t, d))
		}
		if kept {
			return d
		}
	}
	return most
}

func rounded(x float64, d int) float64 {
	r, _ := strconv.ParseFloat(strconv.FormatFloat(x, 'f', d, 64), 64)
	return r
}

// Record implements [limen.Ledger].
func (e *Engine) Record(ctx context.Context, d limen.Decision) error {
	return e.recordAt(ctx, d, e.clock(), nil)
}

// recordAt records a decision made at a time. A caller that records many
// gives the subject's ledger, which recordAt reads in place of the store and
// keeps in step; nil reads the store.
func (e *Engine) recordAt(ctx context.Context, d limen.Decision, at time.Time, l *ledger) (rerr error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := d.Validate(); err != nil {
		return err
	}
	defer e.lock(d.Org, d.Subject)()
	c, ok, err := e.st.Case(ctx, d.Key)
	if err != nil {
		return err
	}
	switch {
	case ok && c.Decision != nil:
		return alreadyDecided(d.Key, c.Decision.Verdict)
	case !ok && d.Action == nil:
		return &limen.Error{Code: limen.CodeInvalidDecision, Fields: []string{"action"},
			Detail: fmt.Sprintf("action %s for %s in %s has no prediction, so the decision must carry the action", d.ActionID, d.Subject, d.Org)}
	case !ok:
		dg, err := keep.Digest(*d.Action)
		if err != nil {
			return err
		}
		added, err := e.people.admit(ctx, d.Org, d.Subject)
		if err != nil {
			return err
		}
		defer func() {
			if rerr != nil {
				e.people.release(d.Org, d.Subject, added)
			}
		}()
		var approved []*limen.Target
		if m := e.models.get(subjectKey{d.Org, d.Subject}); m != nil {
			approved = m.ledger.approved()
		} else if l != nil {
			approved = l.approved()
		} else {
			cases, err := e.st.Cases(ctx, d.Org, d.Subject)
			if err != nil {
				return err
			}
			approved = approvedTargets(cases)
		}
		if c, err = e.newCase(ctx, *d.Action, dg, at, approved); err != nil {
			return err
		}
	case d.Action != nil:
		dg, err := keep.Digest(*d.Action)
		if err != nil {
			return err
		}
		if dg != c.Digest {
			return conflict(d.Key)
		}
	}
	d.Action = nil
	c.Decision = &d
	c.DecidedAt = at
	if err := e.st.Put(ctx, c); err != nil {
		return err
	}
	if m := e.models.get(subjectKey{d.Org, d.Subject}); m != nil {
		m.ledger.put(c)
	}
	if l != nil {
		l.put(c)
	}
	return nil
}

// Answer implements [limen.Ledger]. The first answer to an action its
// decision showed a person is the review; every other answer trains only.
func (e *Engine) Answer(ctx context.Context, a limen.Answer) error {
	return e.answerAt(ctx, a, e.clock(), nil)
}

// answerAt records an answer given at a time, and keeps l, the subject's
// ledger if the caller has one, in step.
func (e *Engine) answerAt(ctx context.Context, a limen.Answer, at time.Time, l *ledger) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := a.Validate(); err != nil {
		return err
	}
	k := subjectKey{a.Org, a.Subject}
	unlock := e.lock(a.Org, a.Subject)
	c, ok, err := e.st.Case(ctx, a.Key)
	if err == nil && (!ok || c.Decision == nil) {
		err = &limen.Error{Code: limen.CodeNoDecision, Fields: []string{"action_id"},
			Detail: fmt.Sprintf("action %s for %s in %s has no recorded decision", a.ActionID, a.Subject, a.Org)}
	}
	var m *model
	if err == nil {
		review := estimate.Pending(c.Contract())
		c.Answers = append(c.Answers, limen.RecordedAnswer{Approve: a.Approve, By: cmp.Or(a.By, a.Subject), At: at, Review: review,
			HowAnswered: a.Kept()})
		err = e.st.Put(ctx, c)
	}
	if err == nil {
		// Counted under the subject's lock, so a fit, which reads the
		// subject's answers under the same lock, sees either both the
		// answer and the count or neither.
		if m = e.models.get(k); m != nil {
			m.answers.Add(1)
			m.ledger.put(c)
		}
		if l != nil {
			l.put(c)
		}
	}
	unlock()
	if err != nil {
		return err
	}
	if m != nil && e.inline <= 0 {
		e.schedule(m)
	}
	return nil
}

// Cases implements [limen.Ledger]. The cursor is the ordinal of the last
// case of the previous page.
func (e *Engine) Cases(ctx context.Context, q limen.CaseQuery) (limen.Page, error) {
	if err := ctx.Err(); err != nil {
		return limen.Page{}, err
	}
	if err := q.Validate(); err != nil {
		return limen.Page{}, err
	}
	after := int64(-1)
	if q.Cursor != "" {
		n, err := strconv.ParseInt(q.Cursor, 10, 64)
		if err != nil || n < 0 {
			return limen.Page{}, &limen.Error{Code: limen.CodeInvalidQuery, Fields: []string{"cursor"},
				Detail: fmt.Sprintf("cursor %q is not a cursor this engine returned", q.Cursor)}
		}
		after = n
	}
	limit := cmp.Or(q.Limit, limen.DefaultPageLimit)
	cases, err := e.st.Cases(ctx, q.Org, q.Subject)
	if err != nil {
		return limen.Page{}, err
	}
	page := limen.Page{Entries: []limen.Case{}}
	for _, c := range cases {
		if c.T <= after || (q.ActionID != "" && c.Action.ActionID != q.ActionID) {
			continue
		}
		lc := c.Contract()
		if q.Pending && !estimate.Pending(lc) {
			continue
		}
		if len(page.Entries) == limit {
			page.NextCursor = strconv.FormatInt(after, 10)
			break
		}
		page.Entries = append(page.Entries, lc)
		after = c.T
	}
	return page, nil
}

// Reliability implements [limen.Ledger] with latere.ai/x/limen/estimate. The
// window holds the cases first received in [From, To).
func (e *Engine) Reliability(ctx context.Context, q limen.ReliabilityQuery) (limen.Reliability, error) {
	if err := ctx.Err(); err != nil {
		return limen.Reliability{}, err
	}
	if err := q.Validate(); err != nil {
		return limen.Reliability{}, err
	}
	cases, err := e.st.Cases(ctx, q.Org, q.Subject)
	if err != nil {
		return limen.Reliability{}, err
	}
	// The weights give the certificate its count of considered audits,
	// and nothing else: no rate reads them.
	w := e.policy.Weigh(records(cases))
	var rows []estimate.Row
	for i, c := range cases {
		if c.ReceivedAt.Before(q.From) || !c.ReceivedAt.Before(q.To) {
			continue
		}
		if r, ok := estimate.RowOf(c.Contract(), q.Of); ok {
			r.Considered = w[i].Review == 1
			rows = append(rows, r)
		}
	}
	prof, err := e.effective(ctx, limen.Scope{Org: q.Org}, q.Subject)
	if err != nil {
		return limen.Reliability{}, err
	}
	return limen.Reliability{
		ReliabilityQuery: q,
		FalseAllow:       estimate.Rate(rows, estimate.FalseAllow),
		FalseBlock:       estimate.Rate(rows, estimate.FalseBlock),
		Certificate:      estimate.Certificate(rows, prof.Certify),
	}, nil
}

// profile is the effective profile for a scope: the most specific saved
// one, or the default.
func (e *Engine) profile(ctx context.Context, s limen.Scope) (limen.Profile, error) {
	for _, c := range s.Candidates() {
		p, ok, err := e.st.Profile(ctx, c)
		if err != nil {
			return limen.Profile{}, err
		}
		if ok {
			return p, nil
		}
	}
	return limen.DefaultProfile(limen.Scope{Org: s.Org}), nil
}

// effective is the profile that applies to an action of subject within
// s: the organization's for s, made stricter by the person's own profile
// when one is saved (spec 010).
func (e *Engine) effective(ctx context.Context, s limen.Scope, subject string) (limen.Profile, error) {
	org, err := e.profile(ctx, s)
	if err != nil {
		return limen.Profile{}, err
	}
	own, ok, err := e.st.Profile(ctx, limen.Scope{Org: s.Org, Subject: subject})
	if err != nil || !ok {
		return org, err
	}
	return limen.Stricter(org, own), nil
}

// Profile implements [limen.Admin].
func (e *Engine) Profile(ctx context.Context, s limen.Scope) (limen.Profile, error) {
	if err := ctx.Err(); err != nil {
		return limen.Profile{}, err
	}
	if err := s.Validate(); err != nil {
		return limen.Profile{}, err
	}
	if s.Subject != "" {
		own, ok, err := e.st.Profile(ctx, s)
		if err != nil || ok {
			return own, err
		}
		return e.profile(ctx, limen.Scope{Org: s.Org})
	}
	return e.profile(ctx, s)
}

// DeleteProfile implements [limen.Admin].
func (e *Engine) DeleteProfile(ctx context.Context, s limen.Scope) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.Validate(); err != nil {
		return err
	}
	return e.st.DeleteProfile(ctx, s)
}

// PutProfile implements [limen.Admin].
func (e *Engine) PutProfile(ctx context.Context, p limen.Profile) (limen.Profile, error) {
	if err := ctx.Err(); err != nil {
		return limen.Profile{}, err
	}
	if err := p.Validate(); err != nil {
		return limen.Profile{}, err
	}
	t, err := p.Costs.Thresholds()
	if err != nil {
		return limen.Profile{}, err
	}
	p.Thresholds, p.Default = t, false
	if p.Certify == (limen.Certify{}) {
		p.Certify = limen.DefaultCertify
	}
	if p.Subject != "" {
		// A person's own profile is a record of the person, so it adds
		// them to the organization like a case does. The person's lock
		// keeps a prediction for them from reading the count between the
		// admission and the write.
		defer e.lock(p.Org, p.Subject)()
		added, err := e.people.admit(ctx, p.Org, p.Subject)
		if err != nil {
			return limen.Profile{}, err
		}
		if err := e.st.PutProfile(ctx, p); err != nil {
			e.people.release(p.Org, p.Subject, added)
			return limen.Profile{}, err
		}
		return p, nil
	}
	if err := e.st.PutProfile(ctx, p); err != nil {
		return limen.Profile{}, err
	}
	return p, nil
}

// Forget implements [limen.Admin].
func (e *Engine) Forget(ctx context.Context, org, subject string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := limen.ValidatePerson(org, subject); err != nil {
		return err
	}
	defer e.lock(org, subject)()
	// The write guard is held through the removal, so a snapshot write
	// either finished before it or sees the new count and does not happen.
	g := e.writeGuard(subjectKey{org, subject})
	g.mu.Lock()
	defer g.mu.Unlock()
	g.forgets++
	// Forget is idempotent, so a retry ends a Forget that failed part way.
	if err := e.st.DeleteProfile(ctx, limen.Scope{Org: org, Subject: subject}); err != nil {
		return err
	}
	e.models.drop(subjectKey{org, subject})
	if err := e.st.Forget(ctx, org, subject); err != nil {
		return err
	}
	e.people.remove(org, subject)
	return nil
}

// Replay implements [limen.Admin]. Records are predicted in the order of
// their times, each before its own answer is learned, by a scratch engine
// of this engine's model over a memory store that copies this engine's
// profiles and refits inline every eight answers. With Keep, the decisions
// and answers of the records that this engine does not hold yet are then
// recorded in it, as if they had arrived live, and its models are fitted on
// them.
func (e *Engine) Replay(ctx context.Context, records iter.Seq2[limen.ReplayRecord, error], o limen.ReplayOptions) (limen.ReplayReport, error) {
	recs, err := collect(records)
	if err != nil {
		return limen.ReplayReport{}, err
	}

	// The report comes from a scratch engine, so a replay's suggestions are
	// never mistaken for live ones; keep then adds the history itself to
	// this engine's ledger and models.
	mem := store.NewMemory()
	actions := make([]limen.Action, len(recs))
	for i, r := range recs {
		actions[i] = r.Action
	}
	if err := copyProfilesOf(ctx, e, mem, actions); err != nil {
		return limen.ReplayReport{}, err
	}
	// Inline, so the scratch engine runs no fitter and needs no Close. It
	// holds allows to this engine's cover rule and weights.
	scratch := build(Options{Store: mem, Model: e.ver.model, Inline: 8, MaxLabels: e.opts.MaxLabels,
		MinWeight: keep.OptionOf(e.minWeight), MinSessions: keep.OptionOf(e.minSessions),
		AnswerFloor: keep.OptionOf(e.policy.Floor), AnswerFatigue: keep.OptionOf(e.policy.Fatigue),
		MaxSubjects: -1})

	report := limen.ReplayReport{Records: len(recs), Would: map[limen.Verdict]int{}, Kept: o.Keep}
	var rows []estimate.Row
	for _, r := range recs {
		if err := ctx.Err(); err != nil {
			return limen.ReplayReport{}, err
		}
		p, err := scratch.predictAt(ctx, r.Action, r.At)
		if err != nil {
			return limen.ReplayReport{}, err
		}
		report.Would[p.Verdict]++
		if err := scratch.recordAt(ctx, decisionOf(r, false), r.At, nil); err != nil {
			return limen.ReplayReport{}, err
		}
		row := estimate.Row{Verdict: p.Verdict, Review: r.ReviewProbability, Shown: r.Verdict.Shown()}
		if r.Approve != nil {
			report.Answered++
			if err := scratch.answerAt(ctx, answerOf(r), keep.AnsweredAt(r), nil); err != nil {
				return limen.ReplayReport{}, err
			}
			row.Reviewed, row.Approve = row.Shown, *r.Approve
			switch {
			case p.Verdict == limen.Allow && !*r.Approve:
				report.AllowedDenied++
			case p.Verdict == limen.Block && *r.Approve:
				report.BlockedApproved++
			}
		}
		rows = append(rows, row)
	}
	report.FalseAllow = estimate.Rate(rows, estimate.FalseAllow)
	if !o.Keep {
		return report, nil
	}
	// Refuse a replay that would add more people than an organization has
	// room for before it writes a record, so nothing is kept half way.
	if err := e.replayFits(ctx, recs); err != nil {
		return limen.ReplayReport{}, err
	}
	touched, held, err := e.held(ctx, recs)
	if err != nil {
		return limen.ReplayReport{}, err
	}
	for i, r := range recs {
		l := touched[subjectKey{r.Action.Org, r.Action.Subject}]
		if !held[i].decision {
			if err := e.recordAt(ctx, decisionOf(r, true), r.At, l); err != nil {
				return limen.ReplayReport{}, err
			}
		}
		if r.Approve != nil && !held[i].answer {
			if err := e.answerAt(ctx, answerOf(r), keep.AnsweredAt(r), l); err != nil {
				return limen.ReplayReport{}, err
			}
		}
	}
	// Fit what the replay taught now, rather than after the debounce, for
	// every subject it touched, cached or not.
	for k := range touched {
		if err := e.fitSubject(ctx, k); err != nil {
			return limen.ReplayReport{}, err
		}
	}
	return report, nil
}

// holding is what the ledger holds of a replayed record.
type holding struct{ decision, answer bool }

// held reads the history of each person the records name, once, and what it
// holds of each record, so a replay that stopped part way adds the rest when
// it runs again. It fails when the ledger holds a record otherwise. Each
// record names its own action.
func (e *Engine) held(ctx context.Context, recs []limen.ReplayRecord) (map[subjectKey]*ledger, []holding, error) {
	at := make(map[limen.Key]int, len(recs))
	for i, r := range recs {
		at[r.Action.Key] = i
	}
	ledgers, out := map[subjectKey]*ledger{}, make([]holding, len(recs))
	for _, r := range recs {
		k := subjectKey{r.Action.Org, r.Action.Subject}
		if ledgers[k] != nil {
			continue
		}
		cases, err := e.st.Cases(ctx, k.org, k.subject)
		if err != nil {
			return nil, nil, err
		}
		ledgers[k] = newLedger(cases)
		for _, c := range cases {
			i, ok := at[c.Action.Key]
			if !ok {
				continue
			}
			dg, err := keep.Digest(recs[i].Action)
			switch {
			case err != nil:
				return nil, nil, err
			case dg != c.Digest:
				return nil, nil, conflict(c.Action.Key)
			case c.Decision == nil:
				continue
			case !keep.Agrees(recs[i], *c.Decision, c.DecidedAt, c.Answers):
				return nil, nil, alreadyDecided(c.Action.Key, c.Decision.Verdict)
			}
			out[i] = holding{decision: true, answer: len(c.Answers) > 0}
		}
	}
	return ledgers, out, nil
}

// replayFits checks that the people the records name fit in their
// organizations.
func (e *Engine) replayFits(ctx context.Context, recs []limen.ReplayRecord) error {
	byOrg := map[string][]string{}
	for _, r := range recs {
		byOrg[r.Action.Org] = append(byOrg[r.Action.Org], r.Action.Subject)
	}
	for org, subjects := range byOrg {
		if err := e.people.fits(ctx, org, subjects); err != nil {
			return err
		}
	}
	return nil
}

// answerOf is a replayed record's answer, with how the person gave it.
func answerOf(r limen.ReplayRecord) limen.Answer {
	return limen.Answer{Key: r.Action.Key, Approve: *r.Approve, HowAnswered: r.HowAnswered}
}

// decisionOf is a replayed record's decision, carrying its action when the
// target holds no prediction for it.
func decisionOf(r limen.ReplayRecord, withAction bool) limen.Decision {
	d := limen.Decision{Key: r.Action.Key, Verdict: r.Verdict, ReviewProbability: r.ReviewProbability, Source: r.Source}
	if withAction {
		a := r.Action
		d.Action = &a
	}
	return d
}

// prefixed is the error of the record at index i of a replay: an error of
// the contract with each field under records[i].
func prefixed(err error, i int) error {
	var le *limen.Error
	if !errors.As(err, &le) {
		return err
	}
	prefix := "records[" + strconv.Itoa(i) + "]."
	fields := make([]string, len(le.Fields))
	for j, f := range le.Fields {
		fields[j] = prefix + f
	}
	return &limen.Error{Code: limen.CodeInvalidReplay, Fields: fields, Detail: prefix + " " + le.Detail}
}

// snapshot is what the store keeps of a fitted model: its state and the
// number of answers it was fitted through, so a loaded model knows whether
// answers have arrived since.
type snapshot struct {
	State   gp.State
	Answers int64
}

func encodeSnapshot(s snapshot) ([]byte, error) {
	var buf bytes.Buffer
	if err := gob.NewEncoder(&buf).Encode(s); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func decodeSnapshot(b []byte) (snapshot, error) {
	var s snapshot
	err := gob.NewDecoder(bytes.NewReader(b)).Decode(&s)
	return s, err
}
