// SPDX-FileCopyrightText: 2026 Latere AI
// SPDX-License-Identifier: Apache-2.0

package file

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"latere.ai/x/limen/engine/store/storetest"
)

// cutShort puts a case while a volume has room for a part of its line only,
// and checks that the write failed with that part in the log.
func cutShort(t *testing.T, s *Store, path string) {
	t.Helper()
	full := errors.New("no space left on device")
	defer func(w func(*os.File, []byte) (int, error)) { writeLine = w }(writeLine)
	writeLine = func(f *os.File, b []byte) (int, error) {
		n, err := f.Write(b[:20])
		return n, errors.Join(err, full)
	}
	if err := s.Put(context.Background(), storetest.Case("o", "s", "short", 9)); !errors.Is(err, full) {
		t.Fatalf("a write with no room: %v", err)
	}
	log, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.HasSuffix(log, []byte("\n")) {
		t.Fatal("the write with no room left no part of its line")
	}
}

// opened is a store in dir that holds the case "a", and the path of its log.
func opened(t *testing.T, dir string) (*Store, string) {
	t.Helper()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Put(context.Background(), storetest.Case("o", "s", "a", 0)); err != nil {
		t.Fatal(err)
	}
	return s, filepath.Join(dir, "subjects", "o", "s", "cases.ndjson")
}

// A write that a full volume cut short is not stored, and takes no case
// stored after it with it: each of them is there after a reopen.
func TestShortWrite(t *testing.T) {
	for _, later := range []string{"b", "bc"} {
		t.Run(later, func(t *testing.T) {
			dir := t.TempDir()
			s, path := opened(t, dir)
			cutShort(t, s, path)
			cutShort(t, s, path)
			for i, id := range later {
				if err := s.Put(context.Background(), storetest.Case("o", "s", string(id), int64(i+1))); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			s, err := Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			cs, err := s.Cases(context.Background(), "o", "s")
			if err != nil {
				t.Fatal(err)
			}
			got := ""
			for _, c := range cs {
				got += c.Action.ActionID
			}
			if got != "a"+later {
				t.Errorf("after a reopen the store holds %q, want %q", got, "a"+later)
			}
		})
	}
}

// While the part of a line cannot be taken off the log, a write is refused.
func TestShortWriteStays(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes to a read-only file")
	}
	s, path := opened(t, t.TempDir())
	defer func() { _ = s.Close() }()
	cutShort(t, s, path)
	if err := os.Chmod(path, 0o400); err != nil {
		t.Fatal(err)
	}
	b := storetest.Case("o", "s", "b", 1)
	if err := s.Put(context.Background(), b); err == nil {
		t.Error("a write after a part of a line succeeded")
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	log, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if n := bytes.Count(log, []byte("\n")); n != 2 {
		t.Errorf("the log holds %d lines for 2 cases", n)
	}
}
