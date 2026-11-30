package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/toniarndt/llm-status/internal/errlog"
)

// claudeActiveWindow is how long after its last log line a Claude Code session
// is still shown. It must be longer than claudeBusyLimit: a long answer is
// logged only when it is done, so a busy session is quiet while it works.
const claudeActiveWindow = 10 * time.Minute

// claudeBusyLimit ends a request that never got a logged answer.
const claudeBusyLimit = 5 * time.Minute

// claudeMinTokens leaves short answers out of the speed: in them the wait for
// the first token outweighs the generation.
const claudeMinTokens = 100

// errNotRunning marks a server that is installed but not in use.
var errNotRunning = errors.New("not running")

// claudeCode reads the session logs of Claude Code (~/.claude/projects/<project>/
// <session>.jsonl) and those of their subagents (<project>/<session>/subagents/
// agent-<id>.jsonl). It has no live data, but each finished response is logged
// with its output tokens, so the speed of a response is those tokens divided by
// the time since its request was sent.
type claudeCode struct {
	// projectsDir and now are replaced in tests.
	projectsDir func() (string, error)
	now         func() time.Time
	sessions    map[string]*claudeSession // by log path
	errors      errlog.Logger
}

func newClaudeCode() *claudeCode {
	return &claudeCode{projectsDir: claudeProjectsDir, now: time.Now}
}

func claudeProjectsDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("claude code logs: %w", err)
	}
	return filepath.Join(home, ".claude", "projects"), nil
}

// claudeSession is what one session or subagent log has said so far.
type claudeSession struct {
	offset        int64 // bytes read, up to the last complete line
	project       string
	model         string
	sent          time.Time // last request
	responseID    string
	answered      time.Time        // last line of the latest response
	speed         float64          // tokens per second of the latest long response
	measured      time.Time        // when speed was measured
	contextTokens int              // prompt tokens of the latest response, cached ones included
	runningTool   bool             // the latest response called a tool whose result is not logged yet
	subagents     []*claudeSession // of a session: its recently active subagents, as of the last read
}

func (c *claudeCode) read(context.Context) (Server, error) {
	dir, err := c.projectsDir()
	if err != nil {
		return Server{}, err
	}
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return Server{}, errNotInstalled
	}
	paths, err := filepath.Glob(filepath.Join(dir, "*", "*.jsonl"))
	if err != nil {
		return Server{}, fmt.Errorf("claude code logs: %w", err)
	}
	subagentPaths, err := filepath.Glob(filepath.Join(dir, "*", "*", "subagents", "*.jsonl"))
	if err != nil {
		return Server{}, fmt.Errorf("claude code logs: %w", err)
	}
	subagentsOf := map[string][]string{} // by session log path
	for _, path := range subagentPaths {
		session := filepath.Dir(filepath.Dir(path)) + ".jsonl"
		subagentsOf[session] = append(subagentsOf[session], path)
	}
	if c.sessions == nil {
		c.sessions = map[string]*claudeSession{}
	}
	now := c.now()
	quietBefore := now.Add(-claudeActiveWindow)
	var sessions []*claudeSession
	var errs []error
	for _, path := range paths {
		var subagents []*claudeSession
		for _, subagentPath := range subagentsOf[path] {
			subagent, err := c.readLog(subagentPath, quietBefore)
			if err != nil {
				errs = append(errs, err)
			}
			if subagent != nil {
				subagents = append(subagents, subagent)
			}
		}
		sessionQuietBefore := quietBefore
		if len(subagents) > 0 {
			// A session logs nothing while it waits for its subagents.
			sessionQuietBefore = time.Time{}
		}
		session, err := c.readLog(path, sessionQuietBefore)
		if err != nil {
			errs = append(errs, err)
		}
		if session == nil {
			continue
		}
		session.subagents = subagents
		// Only conversations with a working folder and a request: the session
		// /clear starts holds just the command until the next question.
		if session.project == "" || session.sent.IsZero() && session.answered.IsZero() {
			continue
		}
		sessions = append(sessions, session)
	}
	// One unreadable log only loses its own session.
	c.errors.Report(errors.Join(errs...))
	if len(sessions) == 0 {
		return Server{}, errNotRunning
	}
	return Server{Name: "Claude Code", Live: true, Models: sessionModels(sessions, now, sessionsStatus)}, nil
}

// readLog reads the new lines of one log, unless it was last written before
// quietBefore; then, or when it is gone, it is dropped and nil returned.
func (c *claudeCode) readLog(path string, quietBefore time.Time) (*claudeSession, error) {
	session, err := readSessionLog(c.sessions, path, quietBefore, (*claudeSession).readNewLines)
	if err != nil {
		return nil, fmt.Errorf("claude code log %s: %w", filepath.Base(path), err)
	}
	return session, nil
}

func (s *claudeSession) readNewLines(path string, size int64) error {
	if size < s.offset {
		*s = claudeSession{} // rewritten from the start
	}
	var err error
	s.offset, err = tailLines(path, s.offset, s.add)
	return err
}

// claudeEntry holds the fields of a log line that matter here; the message is
// decoded only for the entry types that have one.
type claudeEntry struct {
	Type      string          `json:"type"`
	Timestamp time.Time       `json:"timestamp"`
	Cwd       string          `json:"cwd"`
	IsMeta    bool            `json:"isMeta"`       // a note by Claude Code, not a request
	EndsTurn  bool            `json:"toolEndsTurn"` // a tool result after which no request follows
	Message   json.RawMessage `json:"message"`
}

type claudeResponse struct {
	ID         string `json:"id"`
	Model      string `json:"model"`
	StopReason string `json:"stop_reason"`
	Usage      *struct {
		InputTokens              int `json:"input_tokens"`
		CacheReadInputTokens     int `json:"cache_read_input_tokens"`
		CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
		OutputTokens             int `json:"output_tokens"`
	} `json:"usage"`
}

type claudeUserMessage struct {
	Content json.RawMessage `json:"content"`
}

// add takes one log line into the session. Lines of other kinds, or ones that
// do not parse, carry nothing needed here and are skipped.
func (s *claudeSession) add(line []byte) {
	var entry claudeEntry
	if json.Unmarshal(line, &entry) != nil {
		return
	}
	if entry.Cwd != "" {
		s.project = filepath.Base(entry.Cwd)
	}
	switch entry.Type {
	case "api-request":
		s.sent = later(s.sent, entry.Timestamp)
	case "user":
		var message claudeUserMessage
		if entry.IsMeta || json.Unmarshal(entry.Message, &message) != nil {
			return
		}
		s.runningTool = false
		text := messageText(message.Content)
		switch {
		case entry.EndsTurn:
			// The tool ended the turn, like the handback of a subagent.
			s.answered = later(s.answered, entry.Timestamp)
		case strings.HasPrefix(text, "[Request interrupted by user"):
			// Cancelled: no answer follows, so the session is not busy.
			s.answered = later(s.answered, entry.Timestamp)
		case strings.HasPrefix(text, "<command-name>"), strings.HasPrefix(text, "<local-command-"):
			// A slash command: a local one (/clear) sends nothing; one that
			// reaches the model logs an api-request, which counts instead.
		default:
			s.sent = later(s.sent, entry.Timestamp)
		}
	case "assistant":
		var response claudeResponse
		if json.Unmarshal(entry.Message, &response) != nil || response.Usage == nil {
			return
		}
		s.addResponse(response, entry.Timestamp)
	}
}

func (s *claudeSession) addResponse(response claudeResponse, at time.Time) {
	if response.Model != "" {
		s.model = strings.TrimPrefix(response.Model, "claude-")
	}
	s.responseID = response.ID
	s.answered = later(s.answered, at)
	s.runningTool = response.StopReason == "tool_use"
	usage := response.Usage
	// A response Claude Code makes up itself, like an error, has no usage.
	if contextTokens := usage.InputTokens + usage.CacheReadInputTokens + usage.CacheCreationInputTokens; contextTokens > 0 {
		s.contextTokens = contextTokens
	}
	tokens := usage.OutputTokens
	if seconds := at.Sub(s.sent).Seconds(); tokens >= claudeMinTokens && seconds > 0 {
		s.speed = float64(tokens) / seconds
		s.measured = at
	}
}

func (s *claudeSession) name() string {
	return sessionName(s.project, s.model)
}

// waiting reports whether the log's latest request waits for its answer.
func (s *claudeSession) waiting(now time.Time) bool {
	return s.sent.After(s.answered) && now.Sub(s.sent) < claudeBusyLimit
}

// busySince is when the oldest request still in progress was sent, or zero
// when the session is idle: its own request waiting for an answer, or one of
// a subagent, which also counts while the subagent runs a tool, since its
// parent waits for the subagent's whole turn.
func (s *claudeSession) busySince(now time.Time) time.Time {
	var since time.Time
	if s.waiting(now) {
		since = s.sent
	}
	for _, subagent := range s.subagents {
		working := subagent.waiting(now) || subagent.runningTool && now.Sub(subagent.sent) < claudeBusyLimit
		if working && (since.IsZero() || subagent.sent.Before(since)) {
			since = subagent.sent
		}
	}
	return since
}

// lastAnswer is the newest answer of the session or its subagents.
func (s *claudeSession) lastAnswer() time.Time {
	answered := s.answered
	for _, subagent := range s.subagents {
		answered = later(answered, subagent.answered)
	}
	return answered
}

// lastSpeed is the speed of the newest long response of the session or its
// subagents, which may use another model than the session.
func (s *claudeSession) lastSpeed() float64 {
	newest := s
	for _, subagent := range s.subagents {
		if subagent.measured.After(newest.measured) {
			newest = subagent
		}
	}
	return newest.speed
}

// sessionsStatus shows sessions of one project and model as one model: busy
// with one request per busy session, otherwise idle since the newest answer
// and at its speed; with the context size of the session answered last.
func sessionsStatus(name string, sessions []*claudeSession, now time.Time) Model {
	model := Model{Name: name, Sessions: len(sessions)}
	var newest *claudeSession
	for _, session := range sessions {
		if since := session.busySince(now); !since.IsZero() {
			// The speed of the request in flight is only logged when it is
			// done, so only its time so far is known.
			model.Generations = append(model.Generations, Generation{Elapsed: now.Sub(since)})
		}
		if newest == nil || session.lastAnswer().After(newest.lastAnswer()) {
			newest = session
		}
	}
	// shortcut: the context limit is not logged and differs by model and plan,
	// so only the size is shown; add the limit once the log names it.
	model.Context = newest.contextTokens
	if model.Busy() {
		return model
	}
	if answered := newest.lastAnswer(); !answered.IsZero() {
		model.Idle = now.Sub(answered)
	}
	model.LastSpeed = newest.lastSpeed()
	return model
}

// messageText is the text a user message starts with; content is a string or a
// list of content blocks ("" for a tool result, which has no text).
func messageText(content json.RawMessage) string {
	var text string
	if json.Unmarshal(content, &text) == nil {
		return text
	}
	var blocks []struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(content, &blocks) != nil || len(blocks) == 0 {
		return ""
	}
	return blocks[0].Text
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
