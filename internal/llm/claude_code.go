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

// claudeBusyLimit ends a turn whose log has been quiet this long, e.g. because
// Claude Code was quit during it.
const claudeBusyLimit = 5 * time.Minute

// claudeMinTokens leaves short answers and turns out of the speed: in them the
// wait for the first token outweighs the generation.
const claudeMinTokens = 100

// errNotRunning marks a server that is installed but not in use.
var errNotRunning = errors.New("not running")

// claudeCode reads the session logs of Claude Code (~/.claude/projects/<project>/
// <session>.jsonl) and those of their subagents (<project>/<session>/subagents/
// agent-<id>.jsonl). It has no live data, but each finished response is logged
// with its output tokens, so the speed of a response is those tokens divided by
// the time since its request was sent. Like Codex and Kiro it is timed by turn:
// from the user's prompt to the response that calls no more tools, so the time
// keeps counting while tools run.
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
	written       time.Time // newest line
	sent          time.Time // last request
	answered      time.Time // last line of the latest response, interruption or handback
	speed         float64   // tokens per second of the latest long response
	measured      time.Time // when speed was measured
	contextTokens int       // prompt tokens of the latest response, cached ones included

	inTurn          bool      // a turn runs: prompted, not yet answered without a tool call
	turnStarted     time.Time // start of the running or last turn
	turnEnded       time.Time // end of the last turn
	turnTokens      int       // output tokens of the turn's responses
	turnSeconds     float64   // generation time of the turn's responses
	responseID      string    // latest response, logged over several lines
	responseTokens  int       // its share of turnTokens
	responseSeconds float64   // its share of turnSeconds
	endResponse     string    // the response that ended the last turn; "" when none did

	subagents []*claudeSession // of a session: its recently active subagents, as of the last read
}

func (c *claudeCode) read(context.Context) (Server, error) {
	dir, err := c.projectsDir()
	if err != nil {
		return Server{}, err
	}
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return Server{}, errNotInstalled
	}
	paths, subagentsOf, err := claudeLogPaths(dir)
	if err != nil {
		return Server{}, fmt.Errorf("claude code logs: %w", err)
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

// claudeLogPaths lists the session logs below dir and, by session log path,
// the logs of their subagents. It reads each folder once: two globs over the
// same tree checked every log a second time, on every poll.
func claudeLogPaths(dir string) (sessions []string, subagentsOf map[string][]string, err error) {
	projects, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	subagentsOf = map[string][]string{}
	for _, project := range projects {
		projectDir := filepath.Join(dir, project.Name())
		// A folder that is gone or unreadable only loses its own sessions.
		entries, _ := os.ReadDir(projectDir)
		for _, entry := range entries {
			path := filepath.Join(projectDir, entry.Name())
			if strings.HasSuffix(entry.Name(), ".jsonl") {
				sessions = append(sessions, path)
				continue
			}
			// Most sessions have no subagents and so no such folder.
			subagents, _ := os.ReadDir(filepath.Join(path, "subagents"))
			for _, subagent := range subagents {
				if strings.HasSuffix(subagent.Name(), ".jsonl") {
					subagentsOf[path+".jsonl"] = append(subagentsOf[path+".jsonl"], filepath.Join(path, "subagents", subagent.Name()))
				}
			}
		}
	}
	return sessions, subagentsOf, nil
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
	s.addEntry(entry)
	s.written = later(s.written, entry.Timestamp)
}

func (s *claudeSession) addEntry(entry claudeEntry) {
	switch entry.Type {
	case "api-request":
		// A slash command that reaches the model logs no prompt, and a prompt
		// may be logged just after its request, so a request starts a turn too.
		s.sent = later(s.sent, entry.Timestamp)
		s.startTurn(entry.Timestamp)
	case "user":
		var message claudeUserMessage
		if entry.IsMeta || json.Unmarshal(entry.Message, &message) != nil {
			return
		}
		text := messageText(message.Content)
		switch {
		case entry.EndsTurn:
			// The tool ended the turn, like the handback of a subagent.
			s.answered = later(s.answered, entry.Timestamp)
			s.endTurn(entry.Timestamp)
		case strings.HasPrefix(text, "[Request interrupted by user"):
			// Cancelled: no answer follows, so the session is not busy.
			s.answered = later(s.answered, entry.Timestamp)
			s.endTurn(entry.Timestamp)
		case strings.HasPrefix(text, "<command-name>"), strings.HasPrefix(text, "<local-command-"):
			// A slash command: a local one (/clear) sends nothing; one that
			// reaches the model logs an api-request, which counts instead.
		default:
			s.sent = later(s.sent, entry.Timestamp)
			// A tool result has no text and continues the turn.
			if text != "" {
				s.startTurn(entry.Timestamp)
			}
		}
	case "assistant":
		var response claudeResponse
		if json.Unmarshal(entry.Message, &response) != nil || response.Usage == nil {
			return
		}
		s.addResponse(response, entry.Timestamp)
	}
}

// startTurn starts a turn at a prompt, unless one runs: a message the user
// sends during a turn joins it. A turn quiet for claudeBusyLimit never ended
// (Claude Code was quit), so a prompt after it starts a new one.
func (s *claudeSession) startTurn(at time.Time) {
	if s.inTurn && at.Sub(s.written) < claudeBusyLimit {
		return
	}
	s.inTurn = true
	s.turnStarted = at
	s.turnTokens, s.turnSeconds = 0, 0
	s.responseTokens, s.responseSeconds = 0, 0
	s.endResponse = ""
}

func (s *claudeSession) endTurn(at time.Time) {
	if !s.inTurn {
		return
	}
	s.inTurn = false
	s.turnEnded = at
	s.endResponse = ""
}

func (s *claudeSession) addResponse(response claudeResponse, at time.Time) {
	if response.Model != "" {
		s.model = strings.TrimPrefix(response.Model, "claude-")
	}
	s.answered = later(s.answered, at)
	usage := response.Usage
	// A response Claude Code makes up itself, like an error, has no usage.
	if contextTokens := usage.InputTokens + usage.CacheReadInputTokens + usage.CacheCreationInputTokens; contextTokens > 0 {
		s.contextTokens = contextTokens
	}
	tokens := usage.OutputTokens
	seconds := max(at.Sub(s.sent).Seconds(), 0)
	if tokens >= claudeMinTokens && seconds > 0 {
		s.speed = float64(tokens) / seconds
		s.measured = at
	}
	s.addToTurn(response, at, tokens, seconds)
}

// addToTurn counts a response line into its turn. Each line of a response
// carries the response's final usage, so a later line replaces the share of
// the earlier ones; one of the response that ended the turn moves its end.
// A response without a stop reason was cut off and keeps the turn running;
// the interruption that follows ends it.
func (s *claudeSession) addToTurn(response claudeResponse, at time.Time, tokens int, seconds float64) {
	endsLastTurn := response.ID != "" && response.ID == s.endResponse
	if !s.inTurn && !endsLastTurn {
		return
	}
	if response.ID != s.responseID {
		s.responseID = response.ID
		s.responseTokens, s.responseSeconds = 0, 0
	}
	s.turnTokens += tokens - s.responseTokens
	s.turnSeconds += seconds - s.responseSeconds
	s.responseTokens, s.responseSeconds = tokens, seconds
	if endsLastTurn {
		s.turnEnded = later(s.turnEnded, at)
		return
	}
	if response.StopReason != "" && response.StopReason != "tool_use" {
		s.endTurn(at)
		s.endResponse = response.ID
	}
}

func (s *claudeSession) name() string {
	return sessionName(s.project, s.model)
}

// busy reports whether a turn of the log runs and its log is not stale.
func (s *claudeSession) busy(now time.Time) bool {
	return s.inTurn && now.Sub(s.written) < claudeBusyLimit
}

// busySince is when the oldest turn still in progress started, or zero when
// the session is idle: its own turn, or one of a subagent. The session's own
// turn also counts while it is quiet for longer than claudeBusyLimit if a
// subagent works, as it logs nothing while it waits for the subagent.
func (s *claudeSession) busySince(now time.Time) time.Time {
	var since time.Time
	subagentBusy := false
	for _, subagent := range s.subagents {
		if !subagent.busy(now) {
			continue
		}
		subagentBusy = true
		if since.IsZero() || subagent.turnStarted.Before(since) {
			since = subagent.turnStarted
		}
	}
	if s.busy(now) || s.inTurn && subagentBusy {
		if since.IsZero() || s.turnStarted.Before(since) {
			since = s.turnStarted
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

// lastTurn is the log's last turn once it ended: its duration, and the model's
// speed in it, output tokens over the generation time of its responses (tool
// runs left out), or 0 for a short turn.
func (s *claudeSession) lastTurn() Generation {
	if s.inTurn || !s.turnEnded.After(s.turnStarted) {
		return Generation{}
	}
	generation := Generation{Elapsed: s.turnEnded.Sub(s.turnStarted)}
	if s.turnTokens >= claudeMinTokens && s.turnSeconds > 0 {
		generation.Speed = float64(s.turnTokens) / s.turnSeconds
	}
	return generation
}

// lastFinished is the last turn of the session or of its subagent whose turn
// ended last.
func (s *claudeSession) lastFinished() Generation {
	newest := s
	for _, subagent := range s.subagents {
		if subagent.turnEnded.After(newest.turnEnded) {
			newest = subagent
		}
	}
	return newest.lastTurn()
}

// responseSpeed is the speed of the newest long response in the running turns
// of the session and its subagents; 0 when none is measured yet.
func (s *claudeSession) responseSpeed() float64 {
	var newest *claudeSession
	for _, log := range append([]*claudeSession{s}, s.subagents...) {
		if !log.inTurn || log.measured.Before(log.turnStarted) {
			continue
		}
		if newest == nil || log.measured.After(newest.measured) {
			newest = log
		}
	}
	if newest == nil {
		return 0
	}
	return newest.speed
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
// with one turn per busy session, otherwise idle since the newest answer, with
// the turn that ended last and the speed of the newest long response; with the
// context size of the session answered last.
func sessionsStatus(name string, sessions []*claudeSession, now time.Time) Model {
	model := Model{Name: name, Sessions: len(sessions)}
	var newest *claudeSession
	for _, session := range sessions {
		if since := session.busySince(now); !since.IsZero() {
			// The turn's speed is only logged once it is done; until then its
			// time so far and the speed of its newest finished response.
			model.Generations = append(model.Generations, Generation{Elapsed: now.Sub(since), ResponseSpeed: session.responseSpeed()})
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
	model.Finished = newest.lastFinished()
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
