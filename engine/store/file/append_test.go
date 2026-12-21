// SPDX-FileCopyrightText: 2026 Latere AI
// SPDX-License-Identifier: Apache-2.0

//go:build darwin || linux

package file_test

import (
	"bytes"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"testing"

	"latere.ai/x/limen/engine/store/file"
	"latere.ai/x/limen/engine/store/storetest"
)

// cutShort puts a case while path can grow by a few bytes only, as on a full
// volume, and checks that the write failed with a part of its line written.
func cutShort(t *testing.T, s *file.Store, path, id string) {
	t.Helper()
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	signal.Ignore(syscall.SIGXFSZ)
	defer signal.Reset(syscall.SIGXFSZ)
	var old syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &old); err != nil {
		t.Fatal(err)
	}
	// Linux holds the end of the file against the limit, and macOS the length
	// of an appending write.
	limit := old
	limit.Cur = 20
	if runtime.GOOS == "linux" {
		limit.Cur += uint64(len(before))
	}
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &limit); err != nil {
		t.Fatal(err)
	}
	put := s.Put(ctx, storetest.Case("o", "s", id, 9))
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &old); err != nil {
		t.Fatal(err)
	}
	if put == nil {
		t.Fatal("a write with no room succeeded")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.HasSuffix(after, []byte("\n")) {
		t.Fatal("the write with no room left no part of its line")
	}
}

// A write that a full volume cut short is not stored, and takes no case
// stored after it with it: each of them is there after a reopen.
func TestShortWrite(t *testing.T) {
	for _, later := range []string{"b", "bc"} {
		t.Run(later, func(t *testing.T) {
			dir := t.TempDir()
			s := open(t, dir)
			if err := s.Put(ctx, storetest.Case("o", "s", "a", 0)); err != nil {
				t.Fatal(err)
			}
			path := logPath(t, dir, "o", "s")
			cutShort(t, s, path, "short")
			cutShort(t, s, path, "short")
			for i, id := range later {
				if err := s.Put(ctx, storetest.Case("o", "s", string(id), int64(i+1))); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			s = open(t, dir)
			defer func() { _ = s.Close() }()
			cs, err := s.Cases(ctx, "o", "s")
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
	dir := t.TempDir()
	s := open(t, dir)
	defer func() { _ = s.Close() }()
	if err := s.Put(ctx, storetest.Case("o", "s", "a", 0)); err != nil {
		t.Fatal(err)
	}
	path := logPath(t, dir, "o", "s")
	cutShort(t, s, path, "short")
	if err := os.Chmod(path, 0o400); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(ctx, storetest.Case("o", "s", "b", 1)); err == nil {
		t.Error("a write after a part of a line succeeded")
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(ctx, storetest.Case("o", "s", "b", 1)); err != nil {
		t.Fatal(err)
	}
	if n := lines(t, path); n != 2 {
		t.Errorf("the log holds %d lines for 2 cases", n)
	}
}
