package llm

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// kiroHome writes Kiro session files, in the formats documented in kiro.go,
// below a temporary sessions folder.
type kiroHome struct {
	t     *testing.T
	dir   string
	start time.Time
}

func newKiroHome(t *testing.T) *kiroHome {
	t.Helper()
	return &kiroHome{t: t, dir: t.TempDir(), start: time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)}
}

func (h *kiroHome) at(offset time.Duration) time.Time {
	return h.start.Add(offset)
}

// write appends content to the file at path (below the sessions folder), or
// replaces it, and dates it at offset.
func (h *kiroHome) write(path, content string, appendTo bool, offset time.Duration) {
	h.t.Helper()
	path = filepath.Join(h.dir, path)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		h.t.Fatal(err)
	}
	flags := os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	if appendTo {
		flags = os.O_CREATE | os.O_WRONLY | os.O_APPEND
	}
	file, err := os.OpenFile(path, flags, 0o600)
	if err != nil {
		h.t.Fatal(err)
	}
	if _, err := file.WriteString(content); err != nil {
		h.t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		h.t.Fatal(err)
	}
	if err := os.Chtimes(path, h.at(offset), h.at(offset)); err != nil {
		h.t.Fatal(err)
	}
}

func (h *kiroHome) cliPrompt(id string, offset time.Duration) {
	h.write("cli/"+id+".jsonl", fmt.Sprintf(`{"version":"1","kind":"Prompt","data":{"message_id":"m1",`+
		`"content":[{"kind":"text","data":"fix it"}],"meta":{"timestamp":%d}}}`+"\n", h.at(offset).Unix()), true, offset)
}

func (h *kiroHome) cliAnswer(id string, offset time.Duration) {
	h.write("cli/"+id+".jsonl", `{"version":"1","kind":"AssistantMessage","data":{"message_id":"m2",`+
		`"content":[{"kind":"text","data":"done"}]}}`+"\n", true, offset)
}

// cliMeta writes the companion file with one finished turn per end, each
// metered at credits.
func (h *kiroHome) cliMeta(id, cwd, model string, credits float64, offset time.Duration, ends ...time.Duration) {
	var turns []string
	for _, end := range ends {
		turns = append(turns, fmt.Sprintf(`{"end_timestamp":%q,"builtin_tool_uses":0,`+
			`"metering_usage":[{"value":%g,"unit":"credit"}],"total_request_count":1}`, h.at(end).Format(time.RFC3339), credits))
	}
	h.write("cli/"+id+".json", fmt.Sprintf(`{"session_id":%q,"cwd":%q,"created_at":%q,"updated_at":%q,`+
		`"session_state":{"rts_model_state":{"model_info":{"model_id":%q}},`+
		`"conversation_metadata":{"user_turn_metadatas":[%s]}}}`,
		id, cwd, h.start.Format(time.RFC3339), h.at(offset).Format(time.RFC3339), model, strings.Join(turns, ",")), false, offset)
}

func (h *kiroHome) ideMeta(id, workspace, model string, offset time.Duration) {
	h.write("a1b2c3/sess_"+id+"/session.json", fmt.Sprintf(`{"id":"sess_%s","title":"Fix","modelId":%q,`+
		`"workspacePaths":[%q]}`, id, model, workspace), false, offset)
}

// ideEvent appends an event; payload is the JSON after its "type".
func (h *kiroHome) ideEvent(id, kind, payload string, offset time.Duration) {
	h.write("a1b2c3/sess_"+id+"/messages.jsonl", fmt.Sprintf(`{"id":"e","timestamp":%q,"payload":{"type":%q%s}}`+"\n",
		h.at(offset).Format("2006-01-02T15:04:05.000Z07:00"), kind, payload), true, offset)
}

// ideTurn logs a whole IDE turn from start to end, billed at credits.
func (h *kiroHome) ideTurn(id string, start, end time.Duration, credits float64) {
	h.ideEvent(id, "user", `,"content":"fix it","images":[],"documents":[]`, start)
	h.ideEvent(id, "turn_start", `,"executionId":"x1"`, start)
	h.ideEvent(id, "assistant", `,"operationType":"Say","content":"Done.","executionId":"x1"`, end)
	h.ideEvent(id, "usage_summary", fmt.Sprintf(`,"promptTurnSummaries":[{"unit":"credit","unitPlural":"credits",`+
		`"usage":%g,"usedTools":[]}],"status":"success","executionId":"x1"`, credits), end)
	h.ideEvent(id, "turn_end", `,"stopReason":"end_turn","executionId":"x1"`, end)
}

// reader reads the sessions as if the clock stood at *now.
func (h *kiroHome) reader(now *time.Time) *kiro {
	return &kiro{sessionsDir: func() (string, error) { return h.dir, nil }, now: func() time.Time { return *now }}
}

func readKiro(t *testing.T, k *kiro) []Model {
	t.Helper()
	server, err := k.read(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if server.Name != "Kiro" || !server.Live {
		t.Fatalf("server = %+v, want Kiro, live", server)
	}
	return server.Models
}

// kiroModel is what a test checks of a Model.
type kiroModel struct {
	name     string
	busy     int           // busy sessions
	elapsed  time.Duration // of the first busy session
	sessions int
	idle     time.Duration
	credits  float64
	finished time.Duration // duration of the turn that ended last, while idle
}

func summarize(model Model) kiroModel {
	// Credits are sums of decimals.
	credits := math.Round(model.Credits*1000) / 1000
	var elapsed time.Duration
	if len(model.Generations) > 0 {
		elapsed = model.Generations[0].Elapsed
	}
	return kiroModel{model.Name, len(model.Generations), elapsed, model.Sessions, model.Idle, credits, model.Finished.Elapsed}
}

func TestKiroRead(t *testing.T) {
	tests := []struct {
		name  string
		write func(h *kiroHome)
		now   time.Duration
		want  []kiroModel
	}{
		{
			name: "cli turn in flight",
			write: func(h *kiroHome) {
				h.cliPrompt("c1", 0)
				h.cliMeta("c1", "/Users/me/app", "claude-sonnet-4.5", 0, 0)
			},
			now:  time.Minute,
			want: []kiroModel{{name: "app · sonnet-4.5", busy: 1, elapsed: time.Minute, sessions: 1}},
		},
		{
			name: "cli turn done",
			write: func(h *kiroHome) {
				h.cliPrompt("c1", 0)
				h.cliAnswer("c1", 30*time.Second)
				h.cliMeta("c1", "/Users/me/app", "claude-sonnet-4.5", 0.13, 30*time.Second, 30*time.Second)
			},
			now:  2 * time.Minute,
			want: []kiroModel{{name: "app · sonnet-4.5", sessions: 1, idle: 90 * time.Second, credits: 0.13, finished: 30 * time.Second}},
		},
		{
			name: "cli second turn in flight",
			write: func(h *kiroHome) {
				h.cliPrompt("c1", 0)
				h.cliPrompt("c1", time.Minute)
				h.cliMeta("c1", "/Users/me/app", "auto", 0.5, time.Minute, 30*time.Second)
			},
			now:  90 * time.Second,
			want: []kiroModel{{name: "app · auto", busy: 1, elapsed: 30 * time.Second, sessions: 1, credits: 0.5}},
		},
		{
			name: "ide turn in flight",
			write: func(h *kiroHome) {
				h.ideMeta("i1", "/Users/me/web", "claude-opus-4.8", 0)
				h.ideEvent("i1", "turn_start", `,"executionId":"x1"`, 0)
			},
			now:  time.Minute,
			want: []kiroModel{{name: "web · opus-4.8", busy: 1, elapsed: time.Minute, sessions: 1}},
		},
		{
			name: "ide turn done",
			write: func(h *kiroHome) {
				h.ideMeta("i1", "/Users/me/web", "claude-opus-4.8", 0)
				h.ideTurn("i1", 0, time.Minute, 1.25)
			},
			now:  3 * time.Minute,
			want: []kiroModel{{name: "web · opus-4.8", sessions: 1, idle: 2 * time.Minute, credits: 1.25, finished: time.Minute}},
		},
		{
			name: "open turn with a quiet log counts as stopped",
			write: func(h *kiroHome) {
				h.ideMeta("i1", "/Users/me/web", "claude-opus-4.8", 0)
				h.ideEvent("i1", "turn_start", `,"executionId":"x1"`, 0)
			},
			now:  kiroBusyLimit + time.Second,
			want: []kiroModel{{name: "web · opus-4.8", sessions: 1}},
		},
		{
			name: "session without metadata yet",
			write: func(h *kiroHome) {
				h.cliPrompt("c1", 0)
			},
			now:  time.Second,
			want: []kiroModel{{name: "Kiro", busy: 1, elapsed: time.Second, sessions: 1}},
		},
		{
			// Sessions of one project and model share a line, CLI and IDE alike.
			name: "grouping",
			write: func(h *kiroHome) {
				h.cliPrompt("c1", 0)
				h.cliMeta("c1", "/Users/me/app", "claude-sonnet-4.5", 0.1, 20*time.Second, 20*time.Second)
				h.cliPrompt("c2", time.Minute)
				h.cliMeta("c2", "/Users/me/app", "claude-sonnet-4.5", 0, time.Minute)
				h.ideMeta("i1", "/Users/me/app", "claude-sonnet-4.5", 0)
				h.ideTurn("i1", 0, 40*time.Second, 2)
				h.ideMeta("i2", "/Users/me/web", "claude-opus-4.8", 0)
				h.ideTurn("i2", 0, 30*time.Second, 1)
			},
			now: 2 * time.Minute,
			want: []kiroModel{
				{name: "app · sonnet-4.5", busy: 1, elapsed: time.Minute, sessions: 3, credits: 2.1},
				{name: "web · opus-4.8", sessions: 1, idle: 90 * time.Second, credits: 1, finished: 30 * time.Second},
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			h := newKiroHome(t)
			test.write(h)
			now := h.at(test.now)
			models := readKiro(t, h.reader(&now))
			if len(models) != len(test.want) {
				t.Fatalf("models = %+v, want %+v", models, test.want)
			}
			for i, model := range models {
				if got := summarize(model); got != test.want[i] {
					t.Errorf("model %d = %+v, want %+v", i, got, test.want[i])
				}
				for _, generation := range append(model.Generations, model.Finished) {
					if generation.Speed != 0 || generation.Tokens != 0 {
						t.Errorf("generation = %+v, want no speed or tokens", generation)
					}
				}
			}
		})
	}
}

// Each poll reads only what was added since the last one.
func TestKiroReadTail(t *testing.T) {
	t.Run("ide", func(t *testing.T) {
		h := newKiroHome(t)
		h.ideMeta("i1", "/Users/me/web", "claude-opus-4.8", 0)
		h.ideEvent("i1", "turn_start", `,"executionId":"x1"`, 0)
		now := h.at(10 * time.Second)
		k := h.reader(&now)
		if got := summarize(readKiro(t, k)[0]); got.busy != 1 {
			t.Fatalf("first poll = %+v, want busy", got)
		}
		h.ideEvent("i1", "usage_summary", `,"promptTurnSummaries":[{"usage":0.75}],"executionId":"x1"`, 20*time.Second)
		h.ideEvent("i1", "turn_end", `,"executionId":"x1"`, 20*time.Second)
		now = h.at(30 * time.Second)
		want := kiroModel{name: "web · opus-4.8", sessions: 1, idle: 10 * time.Second, credits: 0.75, finished: 20 * time.Second}
		if got := summarize(readKiro(t, k)[0]); got != want {
			t.Fatalf("second poll = %+v, want %+v", got, want)
		}
		// Nothing new: the credits are not counted again.
		now = h.at(40 * time.Second)
		if got := summarize(readKiro(t, k)[0]); got.credits != 0.75 {
			t.Errorf("third poll credits = %v, want 0.75", got.credits)
		}
	})
	t.Run("cli", func(t *testing.T) {
		h := newKiroHome(t)
		h.cliPrompt("c1", 0)
		h.cliMeta("c1", "/Users/me/app", "claude-sonnet-4.5", 0.2, 20*time.Second, 20*time.Second)
		now := h.at(30 * time.Second)
		k := h.reader(&now)
		if got := summarize(readKiro(t, k)[0]); got.busy != 0 || got.credits != 0.2 {
			t.Fatalf("first poll = %+v, want idle with 0.2 credits", got)
		}
		h.cliPrompt("c1", 40*time.Second)
		now = h.at(45 * time.Second)
		if got := summarize(readKiro(t, k)[0]); got.busy != 1 {
			t.Fatalf("second poll = %+v, want busy", got)
		}
		h.cliMeta("c1", "/Users/me/app", "claude-sonnet-4.5", 0.2, time.Minute, 20*time.Second, time.Minute)
		now = h.at(70 * time.Second)
		want := kiroModel{name: "app · sonnet-4.5", sessions: 1, idle: 10 * time.Second, credits: 0.4, finished: 20 * time.Second}
		if got := summarize(readKiro(t, k)[0]); got != want {
			t.Fatalf("third poll = %+v, want %+v", got, want)
		}
	})
}

func TestKiroReadNotRunning(t *testing.T) {
	t.Run("not installed", func(t *testing.T) {
		now := time.Now()
		k := &kiro{sessionsDir: func() (string, error) { return filepath.Join(t.TempDir(), "missing"), nil },
			now: func() time.Time { return now }}
		if _, err := k.read(context.Background()); !errors.Is(err, errNotInstalled) {
			t.Errorf("err = %v, want errNotInstalled", err)
		}
	})
	t.Run("sessions quiet too long", func(t *testing.T) {
		h := newKiroHome(t)
		h.cliPrompt("c1", 0)
		h.cliMeta("c1", "/Users/me/app", "auto", 0, 0, 0)
		now := h.at(kiroActiveWindow + time.Second)
		if _, err := h.reader(&now).read(context.Background()); !errors.Is(err, errNotRunning) {
			t.Errorf("err = %v, want errNotRunning", err)
		}
	})
}
