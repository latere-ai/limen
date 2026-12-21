// SPDX-FileCopyrightText: 2026 Latere AI
// SPDX-License-Identifier: Apache-2.0

package stub

import (
	"encoding/json/jsontext"
	"testing"

	"latere.ai/x/limen"
)

// The digest of an action with every field set is these bytes, in the engine
// and in the stub alike: it is stored with the case and compared for as long
// as the case lives.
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
		got, err := digest(c.a)
		if err != nil {
			t.Fatal(err)
		}
		if got != c.want {
			t.Errorf("%s: digest %s, want %s", c.name, got, c.want)
		}
	}
}
