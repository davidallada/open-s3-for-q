// Package activity is the log of what happened to the app's state: one plain
// sentence per event, kept in an append-only file of JSON lines.
package activity

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/davidallada/open-s3-for-q/internal/registry"
)

// At start, a file of more than trimAbove entries is rewritten with the newest trimTo.
const trimAbove, trimTo = 2000, 1000

// Entry is one event: when it happened and the sentence that says what.
type Entry struct {
	Time time.Time `json:"time"`
	Text string    `json:"text"`
}

// Log is the activity log, safe for concurrent use. It keeps in memory every
// entry of its file; the file is trimmed only when it is opened. Only a file
// that cannot be read fails Open: writing it never does.
type Log struct {
	path    string
	mu      sync.Mutex
	entries []Entry // oldest first, as in the file
	cut     bool    // the file may end in the middle of a line
}

// Open reads the log at path. A missing file is an empty log.
func Open(path string) (*Log, error) {
	l := &Log{path: path}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return l, nil
	}
	if err != nil {
		return nil, err
	}
	for line := range bytes.SplitSeq(data, []byte{'\n'}) {
		var e Entry
		// A line a crash cut short is left out; the entries after it are whole.
		if json.Unmarshal(line, &e) == nil {
			l.entries = append(l.entries, e)
		}
	}
	if len(data) > 0 && data[len(data)-1] != '\n' {
		// End the cut line, or the next entry would be written onto it and lost with it.
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
		if err == nil {
			_, err = f.Write([]byte{'\n'})
			err = errors.Join(err, f.Close())
		}
		if err != nil {
			l.cut = true // Add ends it then
			slog.Warn("activity log not ended after a cut line", slog.Any("err", err))
		}
	}
	if len(l.entries) > trimAbove {
		l.entries = slices.Clone(l.entries[len(l.entries)-trimTo:])
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		for _, e := range l.entries {
			enc.Encode(e) //nolint:errcheck // a time and a string always encode
		}
		// The file stays long until a later start can write it; the entries above are all that is used.
		if err := registry.WriteFile(path, buf.Bytes()); err != nil {
			slog.Warn("activity log not trimmed", slog.Any("err", err))
		} else {
			l.cut = false
		}
	}
	return l, nil
}

// Add records that something happened now, and says it in the process log. A
// failure to write it is logged: it must not fail what it records.
func (l *Log) Add(text string) {
	slog.Info("activity", slog.String("text", text))
	e := Entry{Time: time.Now().Round(0), Text: text}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = append(l.entries, e)
	line, _ := json.Marshal(e) // a time and a string always encode
	if l.cut {
		line = append([]byte{'\n'}, line...) // a blank line is left out at the next start
	}
	f, err := os.OpenFile(l.path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err == nil {
		_, err = f.Write(append(line, '\n'))
		err = errors.Join(err, f.Close())
	}
	l.cut = err != nil // a write that failed may have left part of its line
	if err != nil {
		slog.Warn("activity not recorded", slog.String("text", text), slog.Any("err", err))
	}
}

// List returns every entry, newest first.
func (l *Log) List() []Entry {
	l.mu.Lock()
	defer l.mu.Unlock()
	list := slices.Clone(l.entries)
	slices.Reverse(list)
	return list
}
