package llm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// claudeLog writes Claude Code session log lines below a temporary projects folder.
type claudeLog struct {
	t     *testing.T
	dir   string
	path  string
	start time.Time
	last  time.Time // time of the newest line
}

func newClaudeLog(t *testing.T) *claudeLog {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "-Users-me-app"), 0o700); err != nil {
		t.Fatal(err)
	}
	return &claudeLog{t: t, dir: dir, path: filepath.Join(dir, "-Users-me-app", "session.jsonl"),
		start: time.Date(2026, 11, 29, 19, 0, 0, 0, time.UTC)}
}

// add appends one line; at is the offset from the log's start.
func (l *claudeLog) add(at time.Duration, line string) {
	l.t.Helper()
	file, err := os.OpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		l.t.Fatal(err)
	}
	defer file.Close()
	l.last = l.start.Add(at)
	timestamp := l.last.Format(time.RFC3339Nano)
	if _, err := fmt.Fprintf(file, line+"\n", timestamp); err != nil {
		l.t.Fatal(err)
	}
}

func (l *claudeLog) user(at time.Duration, text string) {
	l.add(at, `{"type":"user","timestamp":"%s","cwd":"/Users/me/app","message":{"role":"user","content":"`+text+`"}}`)
}

// assistant appends one line of a response that ends the turn.
func (l *claudeLog) assistant(at time.Duration, id string, outputTokens int) {
	l.add(at, `{"type":"assistant","timestamp":"%s","cwd":"/Users/me/app","message":{"id":"`+id+
		`","model":"claude-opus-5-5","stop_reason":"end_turn","content":[{"type":"text","text":"hi"}],"usage":{"input_tokens":4,"output_tokens":`+
		fmt.Sprint(outputTokens)+`}}}`)
}

// response appends one line of a response that stopped for stopReason; usage
// is its usage object as JSON.
func (l *claudeLog) response(at time.Duration, id, stopReason, usage string) {
	l.add(at, `{"type":"assistant","timestamp":"%s","cwd":"/Users/me/app","message":{"id":"`+id+
		`","model":"claude-opus-5-5","stop_reason":"`+stopReason+`","content":[{"type":"text","text":"hi"}],"usage":`+usage+`}}`)
}

func (l *claudeLog) request(at time.Duration) {
	l.add(at, `{"type":"api-request","timestamp":"%s","id":"r"}`)
}

// toolResult appends the result of a tool; endsTurn marks one after which no
// request follows, like a subagent's handback.
func (l *claudeLog) toolResult(at time.Duration, endsTurn bool) {
	l.add(at, `{"type":"user","timestamp":"%s","cwd":"/Users/me/app","toolEndsTurn":`+fmt.Sprint(endsTurn)+
		`,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"done"}]}}`)
}

// subagent starts the log of a subagent of the session.
func (l *claudeLog) subagent() *claudeLog {
	l.t.Helper()
	dir := filepath.Join(strings.TrimSuffix(l.path, ".jsonl"), "subagents")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		l.t.Fatal(err)
	}
	return &claudeLog{t: l.t, dir: l.dir, path: filepath.Join(dir, "agent-a1.jsonl"), start: l.start}
}

// reader reads the log as if the clock stood at now; files modified within
// claudeActiveWindow of now count as active.
func (l *claudeLog) reader(now time.Time) *claudeCode {
	return &claudeCode{projectsDir: func() (string, error) { return l.dir, nil }, now: func() time.Time { return now }}
}

func (l *claudeLog) touch(at time.Time) {
	l.t.Helper()
	if err := os.Chtimes(l.path, at, at); err != nil {
		l.t.Fatal(err)
	}
}

func readOne(t *testing.T, c *claudeCode) Model {
	t.Helper()
	server, err := c.read(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if server.Name != "Claude Code" || !server.Live || len(server.Models) != 1 {
		t.Fatalf("server = %+v, want Claude Code, live, one session", server)
	}
	return server.Models[0]
}

func TestClaudeCodeRead(t *testing.T) {
	log := newClaudeLog(t)
	log.user(0, "hello")
	log.add(time.Second, `{"type":"api-request","timestamp":"%s","id":"r1"}`)
	// A response is logged as one line per content block; the last one counts.
	log.assistant(3*time.Second, "msg_1", 400)
	log.assistant(5*time.Second, "msg_1", 400)
	now := log.start.Add(65 * time.Second)
	log.touch(now)
	reader := log.reader(now)

	t.Run("finished response", func(t *testing.T) {
		model := readOne(t, reader)
		// 400 tokens from the request at 1 s to the last line at 5 s.
		if model.Name != "app · opus-5-5" || model.Busy() || model.Idle != time.Minute || model.LastSpeed != 100 {
			t.Errorf("model = %+v, want app · opus-5-5, idle 1m, last speed 100", model)
		}
		if reader.sessions[log.path].speed != 100 {
			t.Errorf("speed = %v, want 100", reader.sessions[log.path].speed)
		}
	})
	t.Run("request waiting for its response", func(t *testing.T) {
		log.user(70*time.Second, "next question")
		log.touch(now)
		reader.now = func() time.Time { return log.start.Add(75 * time.Second) }
		model := readOne(t, reader)
		// The speed of the request in flight is not known yet, only its time so far.
		if len(model.Generations) != 1 || model.Generations[0] != (Generation{Elapsed: 5 * time.Second}) {
			t.Errorf("model = %+v, want one generation of 5s without a speed", model)
		}
		status := Status{Servers: []Server{{Models: []Model{model}}}}
		if speed := status.GenerationSpeed(); speed != 0 {
			t.Errorf("GenerationSpeed() = %v, want 0 while no speed is known", speed)
		}
	})
	t.Run("short response keeps the speed", func(t *testing.T) {
		log.assistant(80*time.Second, "msg_2", 20)
		log.touch(now)
		model := readOne(t, reader)
		if model.Busy() || reader.sessions[log.path].speed != 100 {
			t.Errorf("model = %+v, speed = %v; want idle at 100 t/s", model, reader.sessions[log.path].speed)
		}
	})
	t.Run("interrupted request is not busy", func(t *testing.T) {
		log.user(90*time.Second, "go on")
		log.user(91*time.Second, "[Request interrupted by user]")
		log.touch(now)
		if model := readOne(t, reader); model.Busy() {
			t.Errorf("model = %+v, want not busy", model)
		}
	})
}

// Two sessions in the same project with the same model share one line: busy
// if either is, with the speed of the newest answer.
func TestClaudeCodeReadMergesSessions(t *testing.T) {
	log := newClaudeLog(t)
	log.user(0, "first")
	log.assistant(4*time.Second, "msg_1", 400) // 100 t/s
	second := &claudeLog{t: t, dir: log.dir, path: filepath.Join(log.dir, "-Users-me-app", "second.jsonl"), start: log.start}
	second.user(10*time.Second, "other")
	second.assistant(12*time.Second, "msg_2", 400) // 200 t/s
	now := log.start.Add(30 * time.Second)
	log.touch(now)
	second.touch(now)
	reader := log.reader(now)

	model := readOne(t, reader)
	if model.Name != "app · opus-5-5" || model.Sessions != 2 || model.Busy() || model.LastSpeed != 200 || model.Idle != 18*time.Second {
		t.Errorf("model = %+v, want one line for 2 sessions, idle 18s at 200 t/s", model)
	}
	log.user(40*time.Second, "next")
	log.touch(now)
	reader.now = func() time.Time { return log.start.Add(45 * time.Second) }
	if model := readOne(t, reader); len(model.Generations) != 1 || model.Generations[0].Elapsed != 5*time.Second {
		t.Errorf("model = %+v, want the first session busy for 5s", model)
	}
}

// A local command like /clear logs user lines but sends nothing to the model,
// so it must not make the session busy; a command that does reach the model
// logs an api-request and is busy.
func TestClaudeCodeReadLocalCommand(t *testing.T) {
	log := newClaudeLog(t)
	log.user(0, "hello")
	log.assistant(4*time.Second, "msg_1", 400)
	log.add(10*time.Second, `{"type":"user","isMeta":true,"timestamp":"%s","cwd":"/Users/me/app","message":{"role":"user","content":"<local-command-caveat>The command below was run directly</local-command-caveat>"}}`)
	log.user(10*time.Second, "<command-name>/clear</command-name>")
	log.user(10*time.Second, "<local-command-stdout></local-command-stdout>")
	now := log.start.Add(20 * time.Second)
	log.touch(now)
	reader := log.reader(now)
	if model := readOne(t, reader); model.Busy() {
		t.Errorf("model = %+v, want not busy after /clear", model)
	}
	log.user(30*time.Second, "<command-name>/review</command-name>")
	log.add(31*time.Second, `{"type":"api-request","timestamp":"%s","id":"r2"}`)
	now = log.start.Add(35 * time.Second)
	log.touch(now)
	reader.now = func() time.Time { return now }
	if model := readOne(t, reader); !model.Busy() {
		t.Errorf("model = %+v, want busy for a command sent to the model", model)
	}
}

// The session /clear starts has no request yet; it stays hidden until it has.
func TestClaudeCodeReadClearedSession(t *testing.T) {
	log := newClaudeLog(t)
	log.add(0, `{"type":"user","isMeta":true,"timestamp":"%s","cwd":"/Users/me/app","message":{"role":"user","content":"<local-command-caveat>The command below was run directly</local-command-caveat>"}}`)
	log.user(0, "<command-name>/clear</command-name>")
	now := log.start.Add(5 * time.Second)
	log.touch(now)
	reader := log.reader(now)
	if server, err := reader.read(context.Background()); !errors.Is(err, errNotRunning) {
		t.Errorf("server = %+v, err = %v; want the empty session hidden", server, err)
	}
	log.user(10*time.Second, "hello")
	reader.now = func() time.Time { return log.start.Add(12 * time.Second) }
	log.touch(log.start.Add(12 * time.Second))
	if model := readOne(t, reader); model.Name != "app" || !model.Busy() {
		t.Errorf("model = %+v, want app, busy after its first request", model)
	}
}

// A new session has no model until its first answer, but is busy already.
func TestClaudeCodeReadFirstRequest(t *testing.T) {
	log := newClaudeLog(t)
	log.user(0, "hello")
	now := log.start.Add(5 * time.Second)
	log.touch(now)
	if model := readOne(t, log.reader(now)); model.Name != "app" || !model.Busy() {
		t.Errorf("model = %+v, want app, busy", model)
	}
}

func TestClaudeCodeReadPartialLine(t *testing.T) {
	log := newClaudeLog(t)
	log.user(0, "hello")
	log.assistant(4*time.Second, "msg_1", 400)
	// A line Claude Code is still writing: no newline yet.
	file, err := os.OpenFile(log.path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(`{"type":"user","timestamp":"` + log.start.Add(10*time.Second).Format(time.RFC3339Nano) + `","mess`); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	now := log.start.Add(20 * time.Second)
	log.touch(now)
	reader := log.reader(now)
	if model := readOne(t, reader); model.Busy() {
		t.Errorf("model = %+v, want the half-written request ignored", model)
	}
	// Once the line is complete it is read.
	file, err = os.OpenFile(log.path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(`age":{"role":"user","content":"next"}}` + "\n"); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	log.touch(now)
	if model := readOne(t, reader); !model.Busy() {
		t.Errorf("model = %+v, want the completed request read", model)
	}
}

// A session waiting quietly for a long answer stays (Claude Code logs nothing
// until the answer is done); an idle one disappears after claudeActiveWindow.
func TestClaudeCodeReadQuietSession(t *testing.T) {
	log := newClaudeLog(t)
	log.user(0, "hello")
	log.assistant(4*time.Second, "msg_1", 400)
	log.user(10*time.Second, "think hard")
	log.touch(log.start.Add(10 * time.Second))
	reader := log.reader(log.start.Add(20 * time.Second))
	if model := readOne(t, reader); !model.Busy() {
		t.Fatalf("model = %+v, want busy", model)
	}
	reader.now = func() time.Time { return log.start.Add(4 * time.Minute) }
	if model := readOne(t, reader); !model.Busy() {
		t.Errorf("model = %+v, want still busy after 4 quiet minutes", model)
	}
	log.assistant(4*time.Minute, "msg_2", 4000)
	log.touch(log.start.Add(4 * time.Minute))
	reader.now = func() time.Time { return log.start.Add(15 * time.Minute) }
	if _, err := reader.read(context.Background()); !errors.Is(err, errNotRunning) {
		t.Errorf("err = %v, want the idle session gone after 11 quiet minutes", err)
	}
}

func TestClaudeCodeReadNoSession(t *testing.T) {
	t.Run("not installed", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "none")
		c := &claudeCode{projectsDir: func() (string, error) { return missing, nil }, now: time.Now}
		if _, err := c.read(context.Background()); !errors.Is(err, errNotInstalled) {
			t.Errorf("err = %v, want errNotInstalled", err)
		}
	})
	t.Run("no recent session", func(t *testing.T) {
		log := newClaudeLog(t)
		log.user(0, "hello")
		log.touch(log.start)
		_, err := log.reader(log.start.Add(time.Hour)).read(context.Background())
		if !errors.Is(err, errNotRunning) || !notRunning(err) {
			t.Errorf("err = %v, want errNotRunning", err)
		}
	})
}

// A subagent logs into its own file below the session's folder. It is no
// session of its own: while it works its session is busy, even when the
// session itself has not logged for longer than claudeActiveWindow, and its
// long responses count for the session's speed.
func TestClaudeCodeReadSubagents(t *testing.T) {
	const usage = `{"input_tokens":4,"output_tokens":400}`
	// The session asks a subagent at 2 s and waits for it.
	delegate := func(session *claudeLog) {
		session.user(0, "hello")
		session.response(2*time.Second, "msg_1", "tool_use", `{"input_tokens":4,"output_tokens":20}`)
	}
	tests := []struct {
		name     string
		session  func(*claudeLog)
		subagent func(*claudeLog)
		now      time.Duration
		// wantElapsed is the time of the turn in progress; 0 when idle.
		wantElapsed time.Duration
		wantIdle    time.Duration
		wantSpeed   float64
	}{
		{
			name:        "request of a subagent in flight",
			session:     delegate,
			subagent:    func(l *claudeLog) { l.user(3*time.Second, "task"); l.request(4 * time.Second) },
			now:         10 * time.Second,
			wantElapsed: 10 * time.Second,
		},
		{
			name:    "subagent runs a tool",
			session: delegate,
			subagent: func(l *claudeLog) {
				l.request(10 * time.Second)
				l.response(12*time.Second, "msg_a", "tool_use", usage)
			},
			now:         40 * time.Second,
			wantElapsed: 40 * time.Second,
		},
		{
			name:    "session quiet for longer than claudeActiveWindow while its subagent works",
			session: delegate,
			subagent: func(l *claudeLog) {
				l.request(10 * time.Second)
				l.response(12*time.Second, "msg_a", "tool_use", usage)
				l.toolResult(14*time.Minute, false)
				l.request(14 * time.Minute)
			},
			now:         14*time.Minute + 5*time.Second,
			wantElapsed: 14*time.Minute + 5*time.Second,
		},
		{
			name: "background subagent after the session's turn ended",
			session: func(l *claudeLog) {
				l.user(0, "hello")
				l.response(2*time.Second, "msg_1", "end_turn", `{"input_tokens":4,"output_tokens":20}`)
			},
			subagent:    func(l *claudeLog) { l.request(10 * time.Second) },
			now:         12 * time.Second,
			wantElapsed: 2 * time.Second,
		},
		{
			// 400 tokens in 2 s; the handback ends the subagent's turn.
			name: "finished subagent",
			session: func(l *claudeLog) {
				delegate(l)
				l.toolResult(13*time.Second, false)
				l.response(20*time.Second, "msg_2", "end_turn", `{"input_tokens":4,"output_tokens":20}`)
			},
			subagent: func(l *claudeLog) {
				l.request(10 * time.Second)
				l.response(12*time.Second, "msg_a", "tool_use", usage)
				l.toolResult(13*time.Second, true)
			},
			now:       30 * time.Second,
			wantIdle:  10 * time.Second,
			wantSpeed: 200,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			session := newClaudeLog(t)
			test.session(session)
			subagent := session.subagent()
			test.subagent(subagent)
			session.touch(session.last)
			subagent.touch(subagent.last)
			model := readOne(t, session.reader(session.start.Add(test.now)))
			var elapsed time.Duration
			if len(model.Generations) == 1 {
				elapsed = model.Generations[0].Elapsed
			}
			if len(model.Generations) > 1 || elapsed != test.wantElapsed || model.Idle != test.wantIdle ||
				model.LastSpeed != test.wantSpeed || model.Sessions != 1 {
				t.Errorf("model = %+v, want one session, request for %v, idle %v at %v t/s",
					model, test.wantElapsed, test.wantIdle, test.wantSpeed)
			}
		})
	}
}

// While idle, Finished is the turn of the session or subagent that ended last:
// its duration and its own speed, never that of an older one.
func TestClaudeCodeReadFinished(t *testing.T) {
	tests := []struct {
		name     string
		session  func(*claudeLog)
		subagent func(*claudeLog)
		now      time.Duration
		want     Generation
	}{
		{
			// The turn from the prompt at 0 s to the last line at 5 s; 400 tokens
			// from the request at 1 s to that line.
			name: "long answer over several lines",
			session: func(l *claudeLog) {
				l.user(0, "hello")
				l.request(time.Second)
				l.assistant(3*time.Second, "msg_1", 400)
				l.assistant(5*time.Second, "msg_1", 400)
			},
			now:  10 * time.Second,
			want: Generation{Elapsed: 5 * time.Second, Speed: 100},
		},
		{
			name: "short answer after a long one has no speed",
			session: func(l *claudeLog) {
				l.user(0, "hello")
				l.assistant(4*time.Second, "msg_1", 400)
				l.user(10*time.Second, "thanks")
				l.assistant(12*time.Second, "msg_2", 20)
			},
			now:  15 * time.Second,
			want: Generation{Elapsed: 2 * time.Second},
		},
		{
			name: "request in flight",
			session: func(l *claudeLog) {
				l.user(0, "hello")
				l.assistant(4*time.Second, "msg_1", 400)
				l.user(10*time.Second, "next")
			},
			now: 15 * time.Second,
		},
		{
			name: "interrupted request",
			session: func(l *claudeLog) {
				l.user(0, "hello")
				l.assistant(4*time.Second, "msg_1", 400)
				l.user(10*time.Second, "go on")
				l.user(11*time.Second, "[Request interrupted by user]")
			},
			now:  15 * time.Second,
			want: Generation{Elapsed: time.Second},
		},
		{
			// A background subagent: the session's turn ended at 2 s, the
			// subagent's took 400 tokens from its request at 10 s to 12 s.
			name: "subagent answered last",
			session: func(l *claudeLog) {
				l.user(0, "hello")
				l.response(2*time.Second, "msg_1", "end_turn", `{"input_tokens":4,"output_tokens":20}`)
			},
			subagent: func(l *claudeLog) {
				l.request(10 * time.Second)
				l.response(12*time.Second, "msg_a", "end_turn", `{"input_tokens":4,"output_tokens":400}`)
			},
			now:  15 * time.Second,
			want: Generation{Elapsed: 2 * time.Second, Speed: 200},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			session := newClaudeLog(t)
			test.session(session)
			session.touch(session.last)
			if test.subagent != nil {
				subagent := session.subagent()
				test.subagent(subagent)
				subagent.touch(subagent.last)
			}
			if model := readOne(t, session.reader(session.start.Add(test.now))); model.Finished != test.want {
				t.Errorf("Finished = %+v, want %+v", model.Finished, test.want)
			}
		})
	}
}

// The context of a session is the prompt of its latest response, cached parts
// included; a subagent has a context of its own.
func TestClaudeCodeReadContext(t *testing.T) {
	const full = `{"input_tokens":4,"cache_read_input_tokens":100000,"cache_creation_input_tokens":42000,"output_tokens":20}`
	tests := []struct {
		name     string
		session  func(*claudeLog)
		subagent func(*claudeLog)
		want     int
	}{
		{
			name:    "input, cache read and cache creation",
			session: func(l *claudeLog) { l.response(2*time.Second, "msg_1", "end_turn", full) },
			want:    142_004,
		},
		{
			name: "latest response counts",
			session: func(l *claudeLog) {
				l.response(2*time.Second, "msg_1", "end_turn", full)
				l.response(4*time.Second, "msg_2", "end_turn", `{"input_tokens":10,"cache_read_input_tokens":5000,"output_tokens":20}`)
			},
			want: 5010,
		},
		{
			// Claude Code logs an error as a response of its own without tokens.
			name: "response without tokens keeps the context",
			session: func(l *claudeLog) {
				l.response(2*time.Second, "msg_1", "end_turn", full)
				l.response(4*time.Second, "msg_2", "stop_sequence", `{"input_tokens":0,"output_tokens":0}`)
			},
			want: 142_004,
		},
		{
			name:    "subagent context left out",
			session: func(l *claudeLog) { l.response(2*time.Second, "msg_1", "tool_use", full) },
			subagent: func(l *claudeLog) {
				l.response(5*time.Second, "msg_a", "end_turn", `{"input_tokens":900000,"output_tokens":20}`)
			},
			want: 142_004,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			session := newClaudeLog(t)
			session.user(0, "hello")
			test.session(session)
			session.touch(session.last)
			if test.subagent != nil {
				subagent := session.subagent()
				test.subagent(subagent)
				subagent.touch(subagent.last)
			}
			if model := readOne(t, session.reader(session.start.Add(10*time.Second))); model.Context != test.want {
				t.Errorf("Context = %d, want %d", model.Context, test.want)
			}
		})
	}
}

// A Claude Code turn runs from the user's prompt to the response that does not
// call a tool, across all its requests and tool calls, like a Codex or Kiro
// turn: busy, its time so far; once ended, Finished is its whole duration at
// the model's speed (output tokens over the generation time of its responses).
func TestClaudeCodeReadTurn(t *testing.T) {
	const (
		small = `{"input_tokens":4,"output_tokens":20}`
		tool  = `{"input_tokens":4,"output_tokens":200}`
		final = `{"input_tokens":4,"output_tokens":400}`
	)
	// The session asks a subagent at 2 s and waits for it.
	delegate := func(l *claudeLog) {
		l.user(0, "hello")
		l.request(time.Second)
		l.response(2*time.Second, "msg_1", "tool_use", small)
	}
	tests := []struct {
		name     string
		session  func(*claudeLog)
		subagent func(*claudeLog)
		now      time.Duration
		// wantElapsed is the time of the turn in progress; 0 when idle.
		wantElapsed  time.Duration
		wantFinished Generation
	}{
		{
			name: "timer keeps counting across tool calls",
			session: func(l *claudeLog) {
				l.user(0, "hello")
				l.request(time.Second)
				l.response(3*time.Second, "msg_1", "tool_use", tool)
				l.toolResult(10*time.Second, false)
				l.request(10 * time.Second)
			},
			now:         15 * time.Second,
			wantElapsed: 15 * time.Second,
		},
		{
			name: "busy while a tool runs",
			session: func(l *claudeLog) {
				l.user(0, "hello")
				l.request(time.Second)
				l.response(3*time.Second, "msg_1", "tool_use", tool)
			},
			now:         time.Minute,
			wantElapsed: time.Minute,
		},
		{
			name: "user message during the turn does not restart it",
			session: func(l *claudeLog) {
				l.user(0, "hello")
				l.response(3*time.Second, "msg_1", "tool_use", tool)
				l.user(5*time.Second, "also check the tests")
				l.toolResult(8*time.Second, false)
				l.request(8 * time.Second)
			},
			now:         12 * time.Second,
			wantElapsed: 12 * time.Second,
		},
		{
			// Claude Code may log the request just before the prompt.
			name: "request before the prompt starts the turn",
			session: func(l *claudeLog) {
				l.user(0, "hello")
				l.response(2*time.Second, "msg_1", "end_turn", small)
				l.request(20 * time.Second)
				l.user(21*time.Second, "next")
			},
			now:         25 * time.Second,
			wantElapsed: 5 * time.Second,
		},
		{
			// 200 tokens in 2 s (1 s to 3 s) and 400 in 6 s (10 s to 16 s, over
			// two lines of one response): 600 tokens in 8 s.
			name: "end_turn ends the turn",
			session: func(l *claudeLog) {
				l.user(0, "hello")
				l.request(time.Second)
				l.response(3*time.Second, "msg_1", "tool_use", tool)
				l.toolResult(10*time.Second, false)
				l.request(10 * time.Second)
				l.response(12*time.Second, "msg_2", "end_turn", final)
				l.response(16*time.Second, "msg_2", "end_turn", final)
			},
			now:          20 * time.Second,
			wantFinished: Generation{Elapsed: 16 * time.Second, Speed: 75},
		},
		{
			name: "short turn has no speed",
			session: func(l *claudeLog) {
				l.user(0, "hello")
				l.response(2*time.Second, "msg_1", "end_turn", small)
			},
			now:          5 * time.Second,
			wantFinished: Generation{Elapsed: 2 * time.Second},
		},
		{
			name: "interruption ends the turn",
			session: func(l *claudeLog) {
				l.user(0, "hello")
				l.response(2*time.Second, "msg_1", "tool_use", small)
				l.user(5*time.Second, "[Request interrupted by user for tool use]")
			},
			now:          8 * time.Second,
			wantFinished: Generation{Elapsed: 5 * time.Second},
		},
		{
			name: "tool that ends the turn",
			session: func(l *claudeLog) {
				l.user(0, "hello")
				l.response(2*time.Second, "msg_1", "tool_use", small)
				l.toolResult(4*time.Second, true)
			},
			now:          6 * time.Second,
			wantFinished: Generation{Elapsed: 4 * time.Second},
		},
		{
			// Seen when a response is cut off; the interruption that follows
			// ends the turn.
			name: "response without a stop reason keeps the turn",
			session: func(l *claudeLog) {
				l.user(0, "hello")
				l.response(2*time.Second, "msg_1", "", small)
			},
			now:         5 * time.Second,
			wantElapsed: 5 * time.Second,
		},
		{
			name: "busy limit counts from the last line",
			session: func(l *claudeLog) {
				l.user(0, "hello")
				l.response(4*time.Minute, "msg_1", "tool_use", tool)
			},
			now:         8 * time.Minute,
			wantElapsed: 8 * time.Minute,
		},
		{
			name: "turn quiet for claudeBusyLimit is not busy",
			session: func(l *claudeLog) {
				l.user(0, "hello")
				l.response(4*time.Minute, "msg_1", "tool_use", tool)
			},
			now: 9 * time.Minute,
		},
		{
			// Claude Code was quit during the turn and resumed later.
			name: "prompt after a quiet turn starts a new one",
			session: func(l *claudeLog) {
				l.user(0, "hello")
				l.response(time.Minute, "msg_1", "tool_use", tool)
				l.user(7*time.Minute, "hello again")
			},
			now:         7*time.Minute + 10*time.Second,
			wantElapsed: 10 * time.Second,
		},
		{
			name:    "subagent turn keeps the session busy",
			session: delegate,
			subagent: func(l *claudeLog) {
				l.user(3*time.Second, "task")
				l.request(4 * time.Second)
				l.response(6*time.Second, "msg_a", "tool_use", tool)
				l.toolResult(7*time.Second, false)
				l.request(7 * time.Second)
			},
			now:         20 * time.Second,
			wantElapsed: 20 * time.Second,
		},
		{
			// The subagent's turn: 400 tokens from its request at 4 s to 6 s.
			name: "subagent turn ended last",
			session: func(l *claudeLog) {
				l.user(0, "hello")
				l.response(2*time.Second, "msg_1", "end_turn", small)
			},
			subagent: func(l *claudeLog) {
				l.user(3*time.Second, "task")
				l.request(4 * time.Second)
				l.response(6*time.Second, "msg_a", "end_turn", final)
			},
			now:          10 * time.Second,
			wantFinished: Generation{Elapsed: 3 * time.Second, Speed: 200},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			session := newClaudeLog(t)
			test.session(session)
			session.touch(session.last)
			if test.subagent != nil {
				subagent := session.subagent()
				test.subagent(subagent)
				subagent.touch(subagent.last)
			}
			model := readOne(t, session.reader(session.start.Add(test.now)))
			var elapsed time.Duration
			if len(model.Generations) == 1 {
				elapsed = model.Generations[0].Elapsed
			}
			if len(model.Generations) > 1 || elapsed != test.wantElapsed || model.Finished != test.wantFinished {
				t.Errorf("model = %+v, want turn in progress for %v, finished %+v", model, test.wantElapsed, test.wantFinished)
			}
		})
	}
}

// While a turn runs, the speed of its newest long response is known once that
// response is done, so the graph can show the model's speed during the turn.
func TestClaudeCodeReadResponseSpeed(t *testing.T) {
	const tool = `{"input_tokens":4,"output_tokens":200}`
	const final = `{"input_tokens":4,"output_tokens":400}`
	tests := []struct {
		name     string
		session  func(*claudeLog)
		subagent func(*claudeLog)
		now      time.Duration
		want     float64
	}{
		{
			// 200 tokens from the request at 1 s to 3 s.
			name: "response before the tool call",
			session: func(l *claudeLog) {
				l.user(0, "hello")
				l.request(time.Second)
				l.response(3*time.Second, "msg_1", "tool_use", tool)
				l.toolResult(10*time.Second, false)
				l.request(10 * time.Second)
			},
			now:  15 * time.Second,
			want: 100,
		},
		{
			name: "response of an earlier turn does not count",
			session: func(l *claudeLog) {
				l.user(0, "hello")
				l.request(time.Second)
				l.response(3*time.Second, "msg_1", "end_turn", final)
				l.user(20*time.Second, "next")
				l.request(21 * time.Second)
			},
			now:  25 * time.Second,
			want: 0,
		},
		{
			name: "response of a working subagent",
			session: func(l *claudeLog) {
				l.user(0, "hello")
				l.request(time.Second)
				l.response(2*time.Second, "msg_1", "tool_use", `{"input_tokens":4,"output_tokens":20}`)
			},
			subagent: func(l *claudeLog) {
				l.user(3*time.Second, "task")
				l.request(4 * time.Second)
				l.response(6*time.Second, "msg_a", "tool_use", tool)
			},
			now:  10 * time.Second,
			want: 100,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			session := newClaudeLog(t)
			test.session(session)
			session.touch(session.last)
			if test.subagent != nil {
				subagent := session.subagent()
				test.subagent(subagent)
				subagent.touch(subagent.last)
			}
			model := readOne(t, session.reader(session.start.Add(test.now)))
			if len(model.Generations) != 1 || model.Generations[0].ResponseSpeed != test.want {
				t.Errorf("generations = %+v, want one with response speed %v", model.Generations, test.want)
			}
		})
	}
}

func TestClaudeLogPaths(t *testing.T) {
	dir := t.TempDir()
	files := []string{
		"app/one.jsonl",
		"app/one/subagents/agent-a.jsonl",
		"app/one/subagents/agent-a.meta.json",
		"app/two.jsonl",
		"app/two/tool-results/output.txt",
		"web/three.jsonl",
		"notes.txt",
	}
	for _, file := range files {
		path := filepath.Join(dir, file)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sessions, subagentsOf, err := claudeLogPaths(dir)
	if err != nil {
		t.Fatal(err)
	}
	wantSessions := []string{filepath.Join(dir, "app/one.jsonl"), filepath.Join(dir, "app/two.jsonl"), filepath.Join(dir, "web/three.jsonl")}
	if !slices.Equal(sessions, wantSessions) {
		t.Errorf("sessions = %v, want %v", sessions, wantSessions)
	}
	wantSubagents := map[string][]string{
		filepath.Join(dir, "app/one.jsonl"): {filepath.Join(dir, "app/one/subagents/agent-a.jsonl")},
	}
	if !reflect.DeepEqual(subagentsOf, wantSubagents) {
		t.Errorf("subagents = %v, want %v", subagentsOf, wantSubagents)
	}
}
