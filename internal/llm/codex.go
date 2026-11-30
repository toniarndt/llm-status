package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/toniarndt/llm-status/internal/errlog"
)

// codexActiveWindow is how long after its last log line a Codex session is
// still shown, as for Claude Code.
const codexActiveWindow = 10 * time.Minute

// codexBusyLimit ends a turn whose log has gone quiet without completing, e.g.
// because Codex was killed. Codex logs every finished response and tool call,
// so a working turn is rarely quiet this long.
const codexBusyLimit = 5 * time.Minute

// codexMinTokens leaves short turns out of the speed: in them the wait for the
// first token outweighs the generation.
const codexMinTokens = 100

// codex reads the session logs ("rollouts") of the Codex CLI
// ($CODEX_HOME/sessions/YYYY/MM/DD/rollout-*.jsonl, CODEX_HOME defaults to
// ~/.codex). It has no live data, but each turn is logged with its start, its
// end and the session's running output token total, so the speed of a turn is
// its output tokens divided by its duration.
type codex struct {
	// sessionsDir and now are replaced in tests.
	sessionsDir func() (string, error)
	now         func() time.Time
	sessions    map[string]*codexSession // by log path
	errors      errlog.Logger
}

func newCodex() *codex {
	return &codex{sessionsDir: codexSessionsDir, now: time.Now}
}

// codexSessionsDir follows Codex: $CODEX_HOME, else ~/.codex.
func codexSessionsDir() (string, error) {
	home := os.Getenv("CODEX_HOME")
	if home == "" {
		userHome, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("codex logs: %w", err)
		}
		home = filepath.Join(userHome, ".codex")
	}
	return filepath.Join(home, "sessions"), nil
}

// codexSession is what one session log has said so far.
type codexSession struct {
	offset       int64 // bytes read, up to the last complete line
	project      string
	model        string
	lastLine     time.Time
	started      time.Time // last turn start
	finished     time.Time // last turn end, completed or aborted
	outputTokens int64     // session total so far
	turnTokens   int64     // session total when the last turn started
	speed        float64   // tokens per second of the latest long turn
	turnSpeed    float64   // tokens per second of the last turn; 0 when it was short or aborted
}

func (c *codex) read(context.Context) (Server, error) {
	dir, err := c.sessionsDir()
	if err != nil {
		return Server{}, err
	}
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return Server{}, errNotInstalled
	}
	// A resumed session appends to its log in the folder of the day it began,
	// so all days are listed; the active window drops the old ones.
	paths, err := filepath.Glob(filepath.Join(dir, "*", "*", "*", "rollout-*.jsonl"))
	if err != nil {
		return Server{}, fmt.Errorf("codex logs: %w", err)
	}
	if c.sessions == nil {
		c.sessions = map[string]*codexSession{}
	}
	now := c.now()
	var sessions []*codexSession
	var errs []error
	for _, path := range paths {
		// A log compressed since the listing is gone like a deleted one.
		session, err := readSessionLog(c.sessions, path, now.Add(-codexActiveWindow), (*codexSession).readNewLines)
		if err != nil {
			errs = append(errs, fmt.Errorf("codex log %s: %w", filepath.Base(path), err))
			continue
		}
		if session == nil {
			continue
		}
		// Only sessions with a working folder and a turn: a new session logs
		// its metadata before the first prompt.
		if session.project == "" || session.started.IsZero() && session.finished.IsZero() {
			continue
		}
		sessions = append(sessions, session)
	}
	// One unreadable log only loses its own session.
	c.errors.Report(errors.Join(errs...))
	if len(sessions) == 0 {
		return Server{}, errNotRunning
	}
	return Server{Name: "Codex", Live: true, Models: sessionModels(sessions, now, codexStatus)}, nil
}

func (s *codexSession) readNewLines(path string, size int64) error {
	if size < s.offset {
		*s = codexSession{} // rewritten from the start
	}
	var err error
	s.offset, err = tailLines(path, s.offset, s.add)
	return err
}

// codexLine holds the fields of a rollout line that matter here. Verified
// against openai/codex at 1b06a7002eb9610ddbe3c1a489f1b19f126bf580:
//   - codex-rs/history/src/lib.rs: RolloutLine {timestamp, ordinal, flattened RolloutItem}
//   - codex-rs/history/src/rollout_payload.rs: RolloutItem as {"type": "session_meta" |
//     "turn_context" | "event_msg" | …, "payload": …}
//   - codex-rs/protocol/src/protocol.rs: SessionMeta.cwd, TurnContextItem.{cwd, model},
//     EventMsg tagged by "type": task_started, task_complete, turn_aborted,
//     token_count {info: {total_token_usage, last_token_usage: {output_tokens}}}
//   - codex-rs/rollout/src/recorder.rs: sessions/YYYY/MM/DD/rollout-<time>-<id>.jsonl,
//     timestamps in UTC with milliseconds
type codexLine struct {
	Timestamp time.Time    `json:"timestamp"`
	Type      string       `json:"type"`
	Payload   codexPayload `json:"payload"`
}

// codexPayload merges the payload fields of the line types read here.
type codexPayload struct {
	Type  string `json:"type"`  // event_msg kind
	Cwd   string `json:"cwd"`   // session_meta, turn_context
	Model string `json:"model"` // turn_context
	Info  *struct {
		// The running total, not last_token_usage: that covers only one model
		// response, and a turn has one per tool call.
		TotalTokenUsage struct {
			OutputTokens int64 `json:"output_tokens"`
		} `json:"total_token_usage"`
	} `json:"info"` // token_count; null when it only updates rate limits
}

// add takes one log line into the session. Lines of other kinds, or ones that
// do not parse, carry nothing needed here and are skipped.
func (s *codexSession) add(line []byte) {
	var entry codexLine
	if json.Unmarshal(line, &entry) != nil {
		return
	}
	s.lastLine = later(s.lastLine, entry.Timestamp)
	payload := entry.Payload
	switch entry.Type {
	case "session_meta":
		s.setProject(payload.Cwd)
	case "turn_context":
		s.setProject(payload.Cwd)
		if payload.Model != "" {
			s.model = payload.Model
		}
	case "event_msg":
		s.addEvent(payload, entry.Timestamp)
	}
}

func (s *codexSession) setProject(cwd string) {
	if cwd != "" {
		s.project = filepath.Base(cwd)
	}
}

func (s *codexSession) addEvent(event codexPayload, at time.Time) {
	switch event.Type {
	case "task_started":
		s.started = later(s.started, at)
		s.turnTokens = s.outputTokens
	case "token_count":
		if event.Info != nil {
			s.outputTokens = event.Info.TotalTokenUsage.OutputTokens
		}
	case "turn_aborted":
		s.finished = later(s.finished, at)
		s.turnSpeed = 0
	case "task_complete":
		s.finished = later(s.finished, at)
		// shortcut: the turn's duration includes its tool calls, so a turn that
		// runs commands shows less than the model's speed; per-response timing
		// would need the request start, which the rollout does not log.
		tokens := s.outputTokens - s.turnTokens
		s.turnSpeed = 0
		if seconds := at.Sub(s.started).Seconds(); tokens >= codexMinTokens && seconds > 0 {
			s.speed = float64(tokens) / seconds
			s.turnSpeed = s.speed
		}
	}
}

func (s *codexSession) name() string {
	return sessionName(s.project, s.model)
}

// lastTurn is the session's last turn once it ended: its duration and speed.
func (s *codexSession) lastTurn() Generation {
	if !s.finished.After(s.started) {
		return Generation{}
	}
	return Generation{Elapsed: s.finished.Sub(s.started), Speed: s.turnSpeed}
}

// busy reports whether a turn is running and its log is not stale.
func (s *codexSession) busy(now time.Time) bool {
	return s.started.After(s.finished) && now.Sub(s.lastLine) < codexBusyLimit
}

// codexStatus shows sessions of one project and model as one model: busy with
// one request per busy session, otherwise idle since the newest turn end, with
// that turn and the speed of the session's latest long turn.
func codexStatus(name string, sessions []*codexSession, now time.Time) Model {
	model := Model{Name: name, Sessions: len(sessions)}
	var newest *codexSession
	for _, session := range sessions {
		if session.busy(now) {
			// The speed of the running turn is only known when it ends, so
			// only its time so far is shown.
			model.Generations = append(model.Generations, Generation{Elapsed: now.Sub(session.started)})
		}
		if newest == nil || session.finished.After(newest.finished) {
			newest = session
		}
	}
	if model.Busy() {
		return model
	}
	if !newest.finished.IsZero() {
		model.Idle = now.Sub(newest.finished)
	}
	model.LastSpeed = newest.speed
	model.Finished = newest.lastTurn()
	return model
}
