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

// kiroActiveWindow is how long after its last write a Kiro session is still shown.
const kiroActiveWindow = 10 * time.Minute

// kiroBusyLimit ends a turn whose log has been quiet this long: Kiro writes
// while a turn works, so it was most likely stopped before logging its end.
const kiroBusyLimit = 5 * time.Minute

// kiro reads the session logs of Kiro below ~/.kiro/sessions: the CLI and the
// IDE as one server, since both are the same agent and share that folder. Kiro
// logs credits, not tokens, so it shows busy or idle and the credits, no speed.
//
// shortcut: Kiro CLI V1 keeps its sessions in SQLite
// (~/Library/Application Support/kiro-cli/data.sqlite3) and is not read, nor is
// KIRO_HOME. The docs call the V3 store (default since CLI 3.0.0) "SQLite
// database in ~/.kiro/" (https://kiro.dev/docs/cli/chat/session-management/),
// but no source documents such a schema, while several third-party readers
// find V3 writing the sess_* files below, which are read. Confirm on a real
// Kiro 3.x install and add SQLite only if V3 turns out to use it.
type kiro struct {
	// sessionsDir and now are replaced in tests.
	sessionsDir func() (string, error)
	now         func() time.Time
	sessions    map[string]*kiroSession // by event log path
	errors      errlog.Logger
}

func newKiro() *kiro {
	return &kiro{sessionsDir: kiroSessionsDir, now: time.Now}
}

func kiroSessionsDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("kiro sessions: %w", err)
	}
	return filepath.Join(home, ".kiro", "sessions"), nil
}

// kiroSession is what one session's event log and metadata file have said so far.
type kiroSession struct {
	cli         bool
	offset      int64     // bytes of the event log read, up to the last complete line
	metaChanged time.Time // modification time of the metadata file last read
	project     string
	model       string
	started     time.Time // start of the latest turn
	ended       time.Time // end of the latest turn
	credits     float64   // credits of the whole session
	written     time.Time // last write to either file
}

// Kiro CLI V2, ~/.kiro/sessions/cli/<id>.jsonl (event log) and <id>.json
// (metadata and state). Layout: KiroCrew docs/reference/kiro-cli/acp.md and
// src/kiro_crew/session_storage.py (github.com/kirodotdev/KiroCrew); fields:
// parseCliSession in src/providers/kiro.ts and docs/providers/kiro.md of
// github.com/getagentseal/codeburn. A "Prompt" starts a user turn; its end
// and credits are only in the metadata file.
type kiroCLIEvent struct {
	Kind string `json:"kind"`
	Data struct {
		Meta struct {
			Timestamp float64 `json:"timestamp"` // Unix seconds
		} `json:"meta"`
	} `json:"data"`
}

type kiroCLIMeta struct {
	Cwd          string `json:"cwd"`
	SessionState struct {
		ModelState struct {
			ModelInfo struct {
				ModelID string `json:"model_id"`
			} `json:"model_info"`
		} `json:"rts_model_state"`
		ConversationMetadata struct {
			UserTurnMetadatas []struct {
				// A string, so one unexpected format loses only that turn's end.
				EndTimestamp  string `json:"end_timestamp"`
				MeteringUsage []struct {
					Value float64 `json:"value"` // unit "credit"
				} `json:"metering_usage"`
			} `json:"user_turn_metadatas"`
		} `json:"conversation_metadata"`
	} `json:"session_state"`
}

// Kiro IDE and most likely Kiro CLI V3 (per mxmehl/kiro-cli-history and
// seanthegeek/doubleagent, unverified on a real install),
// ~/.kiro/sessions/<workspace hash>/sess_<id>/messages.jsonl
// (append-only events) and session.json (metadata). Source: parseV2Session and
// discoverV2Sessions in src/providers/kiro.ts and docs/providers/kiro.md of
// github.com/getagentseal/codeburn. A turn runs from "turn_start" to
// "turn_end"; "usage_summary" carries its credits.
type kiroIDEEvent struct {
	Timestamp time.Time `json:"timestamp"`
	Payload   struct {
		Type                string `json:"type"`
		PromptTurnSummaries []struct {
			Usage float64 `json:"usage"` // credits; null on some turns
		} `json:"promptTurnSummaries"`
	} `json:"payload"`
}

type kiroIDEMeta struct {
	ModelID        string   `json:"modelId"`
	WorkspacePaths []string `json:"workspacePaths"`
}

func (k *kiro) read(context.Context) (Server, error) {
	dir, err := k.sessionsDir()
	if err != nil {
		return Server{}, err
	}
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return Server{}, errNotInstalled
	}
	cliDir := filepath.Join(dir, "cli")
	cliLogs, err := filepath.Glob(filepath.Join(cliDir, "*.jsonl"))
	if err != nil {
		return Server{}, fmt.Errorf("kiro sessions: %w", err)
	}
	ideLogs, err := filepath.Glob(filepath.Join(dir, "*", "sess_*", "messages.jsonl"))
	if err != nil {
		return Server{}, fmt.Errorf("kiro sessions: %w", err)
	}
	if k.sessions == nil {
		k.sessions = map[string]*kiroSession{}
	}
	now := k.now()
	var sessions []*kiroSession
	var errs []error
	for _, path := range append(cliLogs, ideLogs...) {
		session, err := k.update(path, filepath.Dir(path) == cliDir, now)
		if err != nil {
			errs = append(errs, fmt.Errorf("kiro session %s: %w", path, err))
			continue
		}
		if session == nil {
			continue
		}
		sessions = append(sessions, session)
	}
	// One unreadable session only loses itself.
	k.errors.Report(errors.Join(errs...))
	if len(sessions) == 0 {
		return Server{}, errNotRunning
	}
	return Server{Name: "Kiro", Live: true, Models: sessionModels(sessions, now, kiroStatus)}, nil
}

// update reads what the session at the event log path has written since the
// last poll; nil for a session that is gone, quiet too long or has no turn yet.
func (k *kiro) update(path string, cli bool, now time.Time) (*kiroSession, error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil // deleted since the listing
	}
	if err != nil {
		return nil, err
	}
	metaPath := filepath.Join(filepath.Dir(path), "session.json")
	if cli {
		metaPath = strings.TrimSuffix(path, ".jsonl") + ".json"
	}
	metaInfo, metaErr := os.Stat(metaPath)
	if metaErr != nil && !errors.Is(metaErr, os.ErrNotExist) {
		return nil, metaErr
	}
	written := info.ModTime()
	if metaErr == nil {
		written = later(written, metaInfo.ModTime())
	}
	if now.Sub(written) > kiroActiveWindow {
		delete(k.sessions, path)
		return nil, nil
	}
	session := k.sessions[path]
	if session == nil {
		session = &kiroSession{cli: cli}
		k.sessions[path] = session
	}
	if err := session.readNewLines(path, info.Size()); err != nil {
		return nil, err
	}
	session.written = written
	if metaErr == nil && !metaInfo.ModTime().Equal(session.metaChanged) {
		if err := session.readMeta(metaPath, metaInfo.ModTime()); err != nil {
			return nil, err
		}
	}
	if session.started.IsZero() && session.ended.IsZero() {
		return nil, nil
	}
	return session, nil
}

func (s *kiroSession) readNewLines(path string, size int64) error {
	if size < s.offset {
		*s = kiroSession{cli: s.cli} // rewritten from the start
	}
	add := s.addIDE
	if s.cli {
		add = s.addCLI
	}
	var err error
	s.offset, err = tailLines(path, s.offset, add)
	return err
}

// addCLI takes one CLI event; other kinds, or lines that do not parse, carry
// nothing needed here.
func (s *kiroSession) addCLI(line []byte) {
	var event kiroCLIEvent
	if json.Unmarshal(line, &event) != nil || event.Kind != "Prompt" || event.Data.Meta.Timestamp <= 0 {
		return
	}
	s.started = later(s.started, time.UnixMilli(int64(event.Data.Meta.Timestamp*1000)))
}

func (s *kiroSession) addIDE(line []byte) {
	var event kiroIDEEvent
	if json.Unmarshal(line, &event) != nil {
		return
	}
	switch event.Payload.Type {
	case "turn_start":
		s.started = later(s.started, event.Timestamp)
	case "turn_end":
		s.ended = later(s.ended, event.Timestamp)
	case "usage_summary":
		for _, summary := range event.Payload.PromptTurnSummaries {
			s.credits += summary.Usage
		}
	}
}

// readMeta takes the project and model, and for the CLI the turn ends and
// credits, from the session's metadata file last modified at changed.
func (s *kiroSession) readMeta(path string, changed time.Time) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	// Kiro rewrites the file in place, so a read can catch it half written;
	// metaChanged stays, and the next poll reads it again.
	if s.cli {
		var meta kiroCLIMeta
		if json.Unmarshal(data, &meta) != nil {
			return nil
		}
		s.setCLIMeta(meta)
	} else {
		var meta kiroIDEMeta
		if json.Unmarshal(data, &meta) != nil {
			return nil
		}
		s.model = meta.ModelID
		if len(meta.WorkspacePaths) > 0 {
			s.project = filepath.Base(meta.WorkspacePaths[0])
		}
	}
	s.metaChanged = changed
	return nil
}

func (s *kiroSession) setCLIMeta(meta kiroCLIMeta) {
	if meta.Cwd != "" {
		s.project = filepath.Base(meta.Cwd)
	}
	s.model = meta.SessionState.ModelState.ModelInfo.ModelID
	s.credits = 0
	for _, turn := range meta.SessionState.ConversationMetadata.UserTurnMetadatas {
		for _, usage := range turn.MeteringUsage {
			s.credits += usage.Value
		}
		// A turn still in flight has no end yet.
		if end, err := time.Parse(time.RFC3339Nano, turn.EndTimestamp); err == nil {
			s.ended = later(s.ended, end)
		}
	}
}

// name is "app · sonnet-4.5" like a Claude Code session, "app" while the
// model is not known yet, and "Kiro" without a project.
func (s *kiroSession) name() string {
	project := s.project
	if project == "" {
		project = "Kiro"
	}
	return sessionName(project, strings.TrimPrefix(s.model, "claude-"))
}

// busy reports whether the latest turn has not ended and the log is still written.
func (s *kiroSession) busy(now time.Time) bool {
	return s.started.After(s.ended) && now.Sub(s.written) < kiroBusyLimit
}

// kiroStatus shows sessions of one project and model as one model: one request
// per busy session with its time so far, without a speed as Kiro logs no tokens,
// otherwise idle since the newest turn end, with that turn's duration; credits
// of all its sessions.
func kiroStatus(name string, sessions []*kiroSession, now time.Time) Model {
	model := Model{Name: name, Sessions: len(sessions)}
	var newest *kiroSession
	for _, session := range sessions {
		model.Credits += session.credits
		if session.busy(now) {
			model.Generations = append(model.Generations, Generation{Elapsed: now.Sub(session.started)})
		}
		if newest == nil || session.ended.After(newest.ended) {
			newest = session
		}
	}
	if model.Busy() || newest.ended.IsZero() {
		return model
	}
	model.Idle = now.Sub(newest.ended)
	if newest.ended.After(newest.started) {
		model.Finished = Generation{Elapsed: newest.ended.Sub(newest.started)}
	}
	return model
}
