package llm

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
// <session>.jsonl). It has no live data, but each finished response is logged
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

// claudeSession is what one session log has said so far.
type claudeSession struct {
	offset     int64 // bytes read, up to the last complete line
	project    string
	model      string
	sent       time.Time // last request
	responseID string
	answered   time.Time // last line of the latest response
	speed      float64   // tokens per second of the latest long response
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
	if c.sessions == nil {
		c.sessions = map[string]*claudeSession{}
	}
	now := c.now()
	// Sessions with the same project and model share one line, in log order.
	var names []string
	groups := map[string][]*claudeSession{}
	var errs []error
	for _, path := range paths {
		info, err := os.Stat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue // deleted since the listing
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("claude code log: %w", err))
			continue
		}
		if now.Sub(info.ModTime()) > claudeActiveWindow {
			delete(c.sessions, path)
			continue
		}
		session := c.sessions[path]
		if session == nil {
			session = &claudeSession{}
			c.sessions[path] = session
		}
		if err := session.readNewLines(path, info.Size()); err != nil {
			errs = append(errs, fmt.Errorf("claude code log %s: %w", filepath.Base(path), err))
			continue
		}
		// Only conversations with a working folder and a request: the session
		// /clear starts holds just the command until the next question.
		if session.project == "" || session.sent.IsZero() && session.answered.IsZero() {
			continue
		}
		name := session.name()
		if groups[name] == nil {
			names = append(names, name)
		}
		groups[name] = append(groups[name], session)
	}
	// One unreadable log only loses its own session.
	c.errors.Report(errors.Join(errs...))
	if len(names) == 0 {
		return Server{}, errNotRunning
	}
	server := Server{Name: "Claude Code", Live: true}
	for _, name := range names {
		server.Models = append(server.Models, sessionsStatus(name, groups[name], now))
	}
	return server, nil
}

// readNewLines reads the complete lines added since the last call; a line
// Claude Code is still writing is left for the next one.
func (s *claudeSession) readNewLines(path string, size int64) error {
	if size < s.offset {
		*s = claudeSession{} // rewritten from the start
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	if _, err := file.Seek(s.offset, io.SeekStart); err != nil {
		return err
	}
	reader := bufio.NewReader(file)
	for {
		line, err := reader.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		s.offset += int64(len(line))
		s.add(line)
	}
}

// claudeEntry holds the fields of a log line that matter here; the message is
// decoded only for the entry types that have one.
type claudeEntry struct {
	Type      string          `json:"type"`
	Timestamp time.Time       `json:"timestamp"`
	Cwd       string          `json:"cwd"`
	IsMeta    bool            `json:"isMeta"` // a note by Claude Code, not a request
	Message   json.RawMessage `json:"message"`
}

type claudeResponse struct {
	ID    string `json:"id"`
	Model string `json:"model"`
	Usage *struct {
		OutputTokens int `json:"output_tokens"`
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
		text := messageText(message.Content)
		switch {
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
	tokens := response.Usage.OutputTokens
	if seconds := at.Sub(s.sent).Seconds(); tokens >= claudeMinTokens && seconds > 0 {
		s.speed = float64(tokens) / seconds
	}
}

// name is "app · opus-5-5", or "app" before the first answer names the model.
func (s *claudeSession) name() string {
	if s.model == "" {
		return s.project
	}
	return s.project + " · " + s.model
}

// busy reports whether a request waits for its answer.
func (s *claudeSession) busy(now time.Time) bool {
	return s.sent.After(s.answered) && now.Sub(s.sent) < claudeBusyLimit
}

// sessionsStatus shows sessions of one project and model as one model: busy
// with one request per busy session, otherwise idle since the newest answer
// and at its speed.
func sessionsStatus(name string, sessions []*claudeSession, now time.Time) Model {
	model := Model{Name: name, Sessions: len(sessions)}
	var newest *claudeSession
	for _, session := range sessions {
		if session.busy(now) {
			// shortcut: the speed of the request in flight is only logged when it
			// is done, so the session's last speed stands in until then.
			model.Generations = append(model.Generations, Generation{Speed: session.speed})
		}
		if newest == nil || session.answered.After(newest.answered) {
			newest = session
		}
	}
	if model.Busy() {
		return model
	}
	if !newest.answered.IsZero() {
		model.Idle = now.Sub(newest.answered)
	}
	model.LastSpeed = newest.speed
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
