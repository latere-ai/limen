// SPDX-FileCopyrightText: 2026 Latere AI
// SPDX-License-Identifier: Apache-2.0

package keep

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"testing"

	"latere.ai/x/limen"
)

// A digest is kept with the ledger, so the bytes it is taken over are fixed:
// map keys in order, nil slices as null, and <, > and & escaped.
func TestDigestBytes(t *testing.T) {
	a := limen.Action{Org: "o", Subject: "s", ActionID: "a", Kind: "tool", Name: "bash<&>",
		Effect: limen.EffectWrite, Attributes: map[string]any{"b": 1, "a": "x>y"}}
	b, err := json.Marshal(a, digestJSON)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"org":"o","subject":"s","action_id":"a","kind":"tool","name":"bash\u003c\u0026\u003e","effect":"write","attributes":{"a":"x\u003ey","b":1}}`
	if string(b) != want {
		t.Errorf("digest bytes\n got %s\nwant %s", b, want)
	}
	a.Attributes = nil
	a.Signals = nil
	if b, _ = json.Marshal(a, digestJSON); string(b) != `{"org":"o","subject":"s","action_id":"a","kind":"tool","name":"bash\u003c\u0026\u003e","effect":"write"}` {
		t.Errorf("digest bytes without attributes: %s", b)
	}
}

// The digest of an action with every field set is these bytes: it is stored
// with the case and compared for as long as the case lives.
func TestDigestOfEveryField(t *testing.T) {
	a := limen.Action{
		Org:         "o",
		Subject:     "https://a.example|s",
		ActionID:    "ses/1",
		Actor:       &limen.Actor{Kind: "agent", ID: "agt", Session: "ses"},
		Kind:        "tool",
		Name:        "bash <&> \u2028 \xff",
		Effect:      limen.EffectExternal,
		Reversible:  new(false),
		Input:       jsontext.Value(`{"command":"ls"}`),
		Target:      &limen.Target{Kind: "repo", ID: "x", Class: limen.ClassOwn, Sensitivity: new(0.25)},
		Environment: &limen.Environment{Kind: "host", Credentialed: true, Holds: []string{limen.HoldEgress}, Repositories: "private"},
		Scope:       &limen.ReachClaim{Undo: limen.UndoRecoverable, Crosses: limen.Crosses{Remote: limen.BoundYes}, Contact: limen.ContactFirst},
		Attributes:  map[string]any{"z": "last", "a": 1.5, "m": true, "none": nil},
		Signals:     []limen.Signal{{Source: "rules/1", Verdict: limen.Ask, Score: new(0.5)}},
	}
	for _, c := range []struct {
		name string
		a    limen.Action
		want string
	}{
		{"every field", a, "6c435e68cce23253137d23bb591cc6cc32701817476badfffd6b1489172dfcd1"},
		{"no field", limen.Action{}, "09153113c4816f24634d2266bbdd150823418da943a57e12b07877e014be456d"},
	} {
		got, err := Digest(c.a)
		if err != nil {
			t.Fatal(err)
		}
		if got != c.want {
			t.Errorf("%s: digest %s, want %s", c.name, got, c.want)
		}
	}
}

// An option of zero is the contract's value and a negative one is off, and
// OptionOf gives back an option that sets the same.
func TestSettings(t *testing.T) {
	for option, want := range map[int]int{0: 3, -1: 0, -7: 0, 1: 1, 9: 9} {
		n := SettingOf(option, 3)
		if n != want || SettingOf(OptionOf(n), 3) != n {
			t.Errorf("option %d sets %d, want %d, and its option sets %d", option, n, want, SettingOf(OptionOf(n), 3))
		}
	}
}
