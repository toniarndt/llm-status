package llm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// codexLog writes Codex rollout lines below a temporary sessions folder, in the
// format of codex-rs (see codexLine).
type codexLog struct {
	t     *testing.T
	dir   string
	path  string
	start time.Time
}

func newCodexLog(t *testing.T, dir, id string) *codexLog {
	t.Helper()
	day := filepath.Join(dir, "2026", "11", "29")
	if err := os.MkdirAll(day, 0o700); err != nil {
		t.Fatal(err)
	}
	return &codexLog{t: t, dir: dir, path: filepath.Join(day, "rollout-2026-11-29T19-00-00-"+id+".jsonl"),
		start: time.Date(2026, 11, 29, 19, 0, 0, 0, time.UTC)}
}

// add appends one line; at is the offset from the log's start.
func (l *codexLog) add(at time.Duration, line string) {
	l.t.Helper()
	file, err := os.OpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		l.t.Fatal(err)
	}
	defer file.Close()
	timestamp := l.start.Add(at).Format("2006-01-02T15:04:05.000Z")
	if _, err := fmt.Fprintf(file, line+"\n", timestamp); err != nil {
		l.t.Fatal(err)
	}
}

func (l *codexLog) meta(at time.Duration) {
	l.add(at, `{"timestamp":"%s","type":"session_meta","payload":{"session_id":"s1","id":"s1","timestamp":"2026-11-29T19:00:00.000Z","cwd":"/Users/me/app","originator":"codex_cli_rs","cli_version":"0.99.0","source":"cli","model_provider":"openai"}}`)
}

func (l *codexLog) turnStarted(at time.Duration, model string) {
	l.add(at, `{"timestamp":"%s","type":"turn_context","payload":{"turn_id":"t1","cwd":"/Users/me/app","approval_policy":"on-request","sandbox_policy":{"type":"workspace-write"},"model":"`+model+`","summary":"auto"}}`)
	l.add(at, `{"timestamp":"%s","type":"event_msg","payload":{"type":"task_started","turn_id":"t1","model_context_window":272000}}`)
}

// tokens logs the session's output token total after a model response.
func (l *codexLog) tokens(at time.Duration, totalOutput int) {
	l.add(at, `{"timestamp":"%s","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hi"}]}}`)
	l.add(at, `{"timestamp":"%s","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":900,"cached_input_tokens":0,"output_tokens":`+
		fmt.Sprint(totalOutput)+`,"reasoning_output_tokens":0,"total_tokens":1000},"last_token_usage":{"input_tokens":900,"cached_input_tokens":0,"output_tokens":1,"reasoning_output_tokens":0,"total_tokens":1000},"model_context_window":272000},"rate_limits":null}}`)
}

func (l *codexLog) complete(at time.Duration) {
	l.add(at, `{"timestamp":"%s","type":"event_msg","payload":{"type":"task_complete","turn_id":"t1","last_agent_message":"done"}}`)
}

func (l *codexLog) aborted(at time.Duration) {
	l.add(at, `{"timestamp":"%s","type":"event_msg","payload":{"type":"turn_aborted","turn_id":"t1","reason":"interrupted"}}`)
}

func (l *codexLog) touch(at time.Time) {
	l.t.Helper()
	if err := os.Chtimes(l.path, at, at); err != nil {
		l.t.Fatal(err)
	}
}

// reader reads the logs below dir as if the clock stood at now.
func codexReader(dir string, now time.Time) *codex {
	return &codex{sessionsDir: func() (string, error) { return dir, nil }, now: func() time.Time { return now }}
}

func readOneCodex(t *testing.T, c *codex) Model {
	t.Helper()
	server, err := c.read(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if server.Name != "Codex" || !server.Live || len(server.Models) != 1 {
		t.Fatalf("server = %+v, want Codex, live, one model", server)
	}
	return server.Models[0]
}

func TestCodexRead(t *testing.T) {
	tests := []struct {
		name  string
		write func(l *codexLog)
		now   time.Duration // since the log's start
		// wantElapsed is the time of the running turn; 0 when idle.
		wantElapsed time.Duration
		wantSpeed   float64 // LastSpeed while idle
		wantIdle    time.Duration
		// wantFinished is the last turn while idle, with its own speed only.
		wantFinished Generation
	}{
		{
			name: "completed turn",
			write: func(l *codexLog) {
				l.meta(0)
				l.turnStarted(time.Second, "gpt-5.1-codex")
				l.tokens(3*time.Second, 200)
				l.tokens(5*time.Second, 400) // after a tool call
				l.complete(5 * time.Second)
			},
			// 400 tokens from the start at 1 s to the end at 5 s.
			now: 65 * time.Second, wantSpeed: 100, wantIdle: time.Minute,
			wantFinished: Generation{Elapsed: 4 * time.Second, Speed: 100},
		},
		{
			name: "running turn shows its time",
			write: func(l *codexLog) {
				l.meta(0)
				l.turnStarted(time.Second, "gpt-5.1-codex")
				l.tokens(5*time.Second, 400)
				l.complete(5 * time.Second)
				l.turnStarted(10*time.Second, "gpt-5.1-codex")
				l.tokens(12*time.Second, 450)
			},
			now: 20 * time.Second, wantElapsed: 10 * time.Second,
		},
		{
			name: "short turn keeps the speed",
			write: func(l *codexLog) {
				l.meta(0)
				l.turnStarted(time.Second, "gpt-5.1-codex")
				l.tokens(5*time.Second, 400)
				l.complete(5 * time.Second)
				l.turnStarted(10*time.Second, "gpt-5.1-codex")
				l.tokens(11*time.Second, 420) // 20 tokens in 1 s
				l.complete(11 * time.Second)
			},
			now: 20 * time.Second, wantSpeed: 100, wantIdle: 9 * time.Second,
			wantFinished: Generation{Elapsed: time.Second},
		},
		{
			name: "aborted turn is not busy",
			write: func(l *codexLog) {
				l.meta(0)
				l.turnStarted(time.Second, "gpt-5.1-codex")
				l.tokens(5*time.Second, 400)
				l.complete(5 * time.Second)
				l.turnStarted(10*time.Second, "gpt-5.1-codex")
				l.aborted(12 * time.Second)
			},
			now: 20 * time.Second, wantSpeed: 100, wantIdle: 8 * time.Second,
			wantFinished: Generation{Elapsed: 2 * time.Second},
		},
		{
			name: "turn quiet past the busy limit is not busy",
			write: func(l *codexLog) {
				l.meta(0)
				l.turnStarted(time.Second, "gpt-5.1-codex")
				l.tokens(5*time.Second, 400)
				l.complete(5 * time.Second)
				l.turnStarted(10*time.Second, "gpt-5.1-codex")
			},
			now: 6 * time.Minute, wantSpeed: 100, wantIdle: 6*time.Minute - 5*time.Second,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			log := newCodexLog(t, dir, "a")
			test.write(log)
			now := log.start.Add(test.now)
			log.touch(log.start.Add(min(test.now, 15*time.Second)))
			model := readOneCodex(t, codexReader(dir, now))
			wantBusy := test.wantElapsed > 0
			if model.Name != "app · gpt-5.1-codex" || model.Sessions != 1 || model.Busy() != wantBusy {
				t.Fatalf("model = %+v, want app · gpt-5.1-codex, one session, busy %v", model, wantBusy)
			}
			if wantBusy && model.Generations[0] != (Generation{Elapsed: test.wantElapsed}) {
				t.Errorf("generation = %+v, want only the elapsed %v", model.Generations[0], test.wantElapsed)
			}
			if model.LastSpeed != test.wantSpeed || model.Idle != test.wantIdle {
				t.Errorf("speed = %v, idle = %v; want %v, %v", model.LastSpeed, model.Idle, test.wantSpeed, test.wantIdle)
			}
			if model.Finished != test.wantFinished {
				t.Errorf("Finished = %+v, want %+v", model.Finished, test.wantFinished)
			}
		})
	}
}

// Two sessions in the same project with the same model share one line: busy
// if either is, with the speed of the newest finished turn. Another model gets
// its own line.
func TestCodexReadGroupsSessions(t *testing.T) {
	dir := t.TempDir()
	first := newCodexLog(t, dir, "a")
	first.meta(0)
	first.turnStarted(0, "gpt-5.1-codex")
	first.tokens(4*time.Second, 400) // 100 t/s
	first.complete(4 * time.Second)
	second := newCodexLog(t, dir, "b")
	second.meta(10 * time.Second)
	second.turnStarted(10*time.Second, "gpt-5.1-codex")
	second.tokens(12*time.Second, 400) // 200 t/s
	second.complete(12 * time.Second)
	now := first.start.Add(30 * time.Second)
	first.touch(now)
	second.touch(now)
	reader := codexReader(dir, now)

	model := readOneCodex(t, reader)
	if model.Name != "app · gpt-5.1-codex" || model.Sessions != 2 || model.Busy() || model.LastSpeed != 200 || model.Idle != 18*time.Second {
		t.Errorf("model = %+v, want one line for 2 sessions, idle 18s at 200 t/s", model)
	}
	first.turnStarted(20*time.Second, "gpt-5.1-codex")
	first.touch(now)
	if model := readOneCodex(t, reader); len(model.Generations) != 1 || model.Generations[0].Elapsed != 10*time.Second {
		t.Errorf("model = %+v, want the first session busy for 10s", model)
	}

	third := newCodexLog(t, dir, "c")
	third.meta(0)
	third.turnStarted(0, "gpt-5.1-codex-mini")
	third.touch(now)
	server, err := reader.read(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(server.Models) != 2 || server.Models[1].Name != "app · gpt-5.1-codex-mini" {
		t.Errorf("models = %+v, want a second line for the other model", server.Models)
	}
}

// Each poll reads only the lines added since the last one; a half-written line
// waits until it is complete.
func TestCodexReadTailsAcrossPolls(t *testing.T) {
	dir := t.TempDir()
	log := newCodexLog(t, dir, "a")
	log.meta(0)
	now := log.start.Add(5 * time.Second)
	log.touch(now)
	reader := codexReader(dir, now)
	if _, err := reader.read(context.Background()); !errors.Is(err, errNotRunning) {
		t.Errorf("err = %v, want a session without a turn hidden", err)
	}

	log.turnStarted(time.Second, "gpt-5.1-codex")
	log.touch(now)
	if model := readOneCodex(t, reader); !model.Busy() {
		t.Errorf("model = %+v, want busy after the turn started", model)
	}
	offset := reader.sessions[log.path].offset

	file, err := os.OpenFile(log.path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(`{"timestamp":"2026-11-29T19:00:04.000Z","type":"event_msg","payload":{"type":"task_comp`); err != nil {
		t.Fatal(err)
	}
	log.touch(now)
	if model := readOneCodex(t, reader); !model.Busy() || reader.sessions[log.path].offset != offset {
		t.Errorf("model = %+v, want the half-written end ignored", model)
	}
	if _, err := file.WriteString(`lete","turn_id":"t1","last_agent_message":"done"}}` + "\n"); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	log.touch(now)
	if model := readOneCodex(t, reader); model.Busy() || model.Idle != time.Second {
		t.Errorf("model = %+v, want idle 1s once the end is complete", model)
	}
}

func TestCodexReadNoSession(t *testing.T) {
	t.Run("not installed", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "none")
		if _, err := codexReader(missing, time.Now()).read(context.Background()); !errors.Is(err, errNotInstalled) {
			t.Errorf("err = %v, want errNotInstalled", err)
		}
	})
	t.Run("no recent session", func(t *testing.T) {
		dir := t.TempDir()
		log := newCodexLog(t, dir, "a")
		log.meta(0)
		log.turnStarted(0, "gpt-5.1-codex")
		log.touch(log.start)
		_, err := codexReader(dir, log.start.Add(time.Hour)).read(context.Background())
		if !errors.Is(err, errNotRunning) || !notRunning(err) {
			t.Errorf("err = %v, want errNotRunning", err)
		}
	})
}

func TestCodexSessionsDir(t *testing.T) {
	t.Setenv("CODEX_HOME", "/opt/codex")
	dir, err := codexSessionsDir()
	if err != nil || dir != "/opt/codex/sessions" {
		t.Errorf("dir = %q, err = %v; want /opt/codex/sessions", dir, err)
	}
}
