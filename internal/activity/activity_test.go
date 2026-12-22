package activity

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func open(t *testing.T, path string) *Log {
	t.Helper()
	l, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func texts(l *Log) []string {
	var list []string
	for _, e := range l.List() {
		list = append(list, e.Text)
	}
	return list
}

func TestEntriesAreListedNewestFirstAndOutliveARestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "activity.jsonl")
	l := open(t, path)
	l.Add("first")
	l.Add("second")

	got := texts(open(t, path))
	if strings.Join(got, ",") != "second,first" {
		t.Errorf("after a restart the log lists %q, want second then first", got)
	}
}

func TestALongFileIsTrimmedAtStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "activity.jsonl")
	l := open(t, path)
	for i := range trimAbove + 1 {
		l.Add(fmt.Sprint(i))
	}

	got := texts(open(t, path))
	if len(got) != trimTo || got[0] != fmt.Sprint(trimAbove) || got[trimTo-1] != fmt.Sprint(trimAbove+1-trimTo) {
		t.Fatalf("after trimming: %d entries from %s to %s, want the newest %d", len(got), got[len(got)-1], got[0], trimTo)
	}
	if again := texts(open(t, path)); len(again) != trimTo {
		t.Errorf("the trimmed file holds %d entries, want %d", len(again), trimTo)
	}
}

func TestALineCutShortIsLeftOut(t *testing.T) {
	path := filepath.Join(t.TempDir(), "activity.jsonl")
	open(t, path).Add("whole")
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"time":"2026-11-10T`); err != nil {
		t.Fatal(err)
	}
	f.Close()

	if got := texts(open(t, path)); len(got) != 1 || got[0] != "whole" {
		t.Errorf("log = %q, want only the whole entry", got)
	}
}

// The first entry after a crash does not join the line the crash cut short.
func TestAnEntryAfterALineCutShortOutlivesARestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "activity.jsonl")
	if err := os.WriteFile(path, []byte(`{"time":"2026-11-10T`), 0o600); err != nil {
		t.Fatal(err)
	}
	open(t, path).Add("after the crash")

	if got := texts(open(t, path)); len(got) != 1 || got[0] != "after the crash" {
		t.Errorf("log = %q, want the entry written after the crash", got)
	}
}

// A failed write does not fail the caller; the entry is still listed.
func TestAFailedWriteKeepsTheEntryInMemory(t *testing.T) {
	l := open(t, filepath.Join(t.TempDir(), "missing-dir", "activity.jsonl"))
	l.Add("kept")
	if got := texts(l); len(got) != 1 || got[0] != "kept" {
		t.Errorf("log = %q, want the entry", got)
	}
}

// Trimming is housekeeping: a log that cannot be rewritten, as on a full volume, still opens, and
// the server starts.
func TestALogThatCannotBeTrimmedStillOpens(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root makes files in a read-only directory")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "activity.jsonl")
	l := open(t, path)
	for i := range trimAbove + 1 {
		l.Add(fmt.Sprint(i))
	}
	// No new file can be made, so the shorter copy cannot be written.
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })

	l = open(t, path)
	if got := texts(l); len(got) != trimTo || got[0] != fmt.Sprint(trimAbove) {
		t.Fatalf("log lists %d entries, want the newest %d", len(got), trimTo)
	}
	l.Add("after")
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := texts(open(t, path)); got[0] != "after" || got[1] != fmt.Sprint(trimAbove) {
		t.Errorf("after a restart the newest entries are %q, want the one added and the last before it", got[:2])
	}
}

// A cut line that cannot be ended at start does not stop the server, and the next entry that is
// written still does not join it.
func TestALineCutShortThatCannotBeEndedStillOpens(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes a read-only file")
	}
	path := filepath.Join(t.TempDir(), "activity.jsonl")
	open(t, path).Add("whole")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(data, `{"time":"2026-11-10T`...), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o400); err != nil {
		t.Fatal(err)
	}

	l := open(t, path)
	l.Add("while it cannot be written")
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	l.Add("after")
	if got, want := strings.Join(texts(open(t, path)), ","), "after,whole"; got != want {
		t.Errorf("after a restart the log lists %q, want %q", got, want)
	}
}
