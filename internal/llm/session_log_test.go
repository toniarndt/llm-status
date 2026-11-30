package llm

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// lineLog collects the lines a log has passed so far.
type lineLog struct {
	offset int64
	lines  []string
}

func (l *lineLog) readNewLines(path string, _ int64) error {
	var err error
	l.offset, err = tailLines(path, l.offset, func(line []byte) { l.lines = append(l.lines, string(line)) })
	return err
}

func writeLog(t *testing.T, path, content string, written time.Time) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, written, written); err != nil {
		t.Fatal(err)
	}
}

func TestReadSessionLog(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	quietBefore := now.Add(-time.Minute)
	path := filepath.Join(t.TempDir(), "a.jsonl")
	sessions := map[string]*lineLog{}

	// A half-written line waits for its end.
	writeLog(t, path, "one\ntw", now)
	session, err := readSessionLog(sessions, path, quietBefore, (*lineLog).readNewLines)
	if err != nil {
		t.Fatal(err)
	}
	if session == nil || !slices.Equal(session.lines, []string{"one\n"}) || sessions[path] != session {
		t.Fatalf("session = %+v, want the first line, kept by path", session)
	}
	writeLog(t, path, "one\ntwo\n", now)
	if _, err := readSessionLog(sessions, path, quietBefore, (*lineLog).readNewLines); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(session.lines, []string{"one\n", "two\n"}) {
		t.Errorf("lines = %q, want each line once", session.lines)
	}

	tests := []struct {
		name  string
		write func()
	}{
		{name: "quiet log", write: func() { writeLog(t, path, "one\ntwo\n", quietBefore.Add(-time.Second)) }},
		{name: "deleted log", write: func() {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			sessions[path] = &lineLog{}
			test.write()
			session, err := readSessionLog(sessions, path, quietBefore, (*lineLog).readNewLines)
			if session != nil || err != nil || len(sessions) != 0 {
				t.Errorf("session, err = %+v, %v; sessions = %v; want the session dropped", session, err, sessions)
			}
		})
	}
}

type namedLog string

func (n namedLog) name() string { return string(n) }

func TestSessionModels(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	status := func(name string, sessions []namedLog, _ time.Time) Model {
		return Model{Name: name, Sessions: len(sessions)}
	}
	models := sessionModels([]namedLog{"b", "a", "b"}, now, status)
	want := []Model{{Name: "b", Sessions: 2}, {Name: "a", Sessions: 1}}
	if len(models) != len(want) || models[0].Name != want[0].Name || models[0].Sessions != want[0].Sessions ||
		models[1].Name != want[1].Name || models[1].Sessions != want[1].Sessions {
		t.Errorf("models = %+v, want %+v", models, want)
	}
}

func TestSessionName(t *testing.T) {
	if got := sessionName("app", ""); got != "app" {
		t.Errorf(`sessionName("app", "") = %q, want "app"`, got)
	}
	if got := sessionName("app", "opus-5-5"); got != "app · opus-5-5" {
		t.Errorf(`sessionName("app", "opus-5-5") = %q, want "app · opus-5-5"`, got)
	}
}
