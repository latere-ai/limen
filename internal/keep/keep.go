// SPDX-FileCopyrightText: 2026 Latere AI
// SPDX-License-Identifier: Apache-2.0

// Package keep holds what every implementation of the service and every
// store does the same way with what it keeps: the digest that names an
// action, the JSON of a stored value, and the reading of an option that is
// kept as a setting.
package keep

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"reflect"
	"time"

	"latere.ai/x/limen"
)

// JSON writes what a store keeps: map keys in order, so the same value is
// the same bytes, and invalid UTF-8 in a string replaced.
var JSON = json.JoinOptions(
	json.Deterministic(true),
	jsontext.AllowInvalidUTF8(true),
)

// digestJSON writes an action the way its digest is taken. Digests are kept
// with the ledger and compared on later requests, so the bytes stay fixed:
// map keys in order, nil slices and maps as null, and <, > and & escaped.
var digestJSON = json.JoinOptions(
	json.Deterministic(true),
	json.FormatNilSliceAsNull(true),
	json.FormatNilMapAsNull(true),
	jsontext.EscapeForHTML(true),
	jsontext.EscapeForJS(true),
	jsontext.AllowInvalidUTF8(true),
)

// Digest names an action by every field but its input: the input is read
// at prediction time and never kept, so it cannot tell two actions apart
// later.
func Digest(a limen.Action) (string, error) {
	a.Input = nil
	b, err := json.Marshal(a, digestJSON)
	if err != nil {
		return "", fmt.Errorf("digest of action %s: %w", a.ActionID, err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// Agrees reports whether a case that has a decision says what a replayed
// record says: the same decision at the same time and, once the case has an
// answer, the same first answer. A record without an answer says nothing
// about one.
func Agrees(r limen.ReplayRecord, d limen.Decision, decidedAt time.Time, answers []limen.RecordedAnswer) bool {
	if d.Verdict != r.Verdict || d.ReviewProbability != r.ReviewProbability || d.Source != r.Source || !decidedAt.Equal(r.At) {
		return false
	}
	if r.Approve == nil || len(answers) == 0 {
		return true
	}
	a := answers[0]
	return a.Approve == *r.Approve && a.By == r.Action.Subject && a.At.Equal(AnsweredAt(r)) &&
		reflect.DeepEqual(a.HowAnswered, r.Kept())
}

// AnsweredAt is when a replayed record's answer came: its AnsweredAt, or the
// record's time when it has none, so the time Limen measures is zero.
func AnsweredAt(r limen.ReplayRecord) time.Time {
	if r.AnsweredAt.IsZero() {
		return r.At
	}
	return r.AnsweredAt
}

// SettingOf is the setting an option sets: zero is the contract's value
// def, and a negative value turns the setting off.
func SettingOf[T int | time.Duration](option, def T) T {
	switch {
	case option == 0:
		return def
	case option < 0:
		return 0
	}
	return option
}

// OptionOf is the option that sets n, the inverse of SettingOf: a setting
// that is off is a negative option.
func OptionOf[T int | time.Duration](n T) T {
	if n == 0 {
		return -1
	}
	return n
}
