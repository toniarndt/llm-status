package llm

import (
	"bufio"
	"errors"
	"io"
	"os"
	"time"
)

// The coding agents (Claude Code, Codex, Kiro) have no live data; they are
// read from the session logs they append to, one session per log.

// readSessionLog reads the new lines of the log at path into its session in
// sessions, unless the log was last written before quietBefore; then, or when
// it is gone, its session is dropped and nil returned. readNewLines gets the
// session, the path and the log's size.
func readSessionLog[S any](sessions map[string]*S, path string, quietBefore time.Time,
	readNewLines func(*S, string, int64) error,
) (*S, error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		delete(sessions, path) // deleted since the listing
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if info.ModTime().Before(quietBefore) {
		delete(sessions, path)
		return nil, nil
	}
	session := sessions[path]
	if session == nil {
		session = new(S)
		sessions[path] = session
	}
	if err := readNewLines(session, path, info.Size()); err != nil {
		return nil, err
	}
	return session, nil
}

// tailLines passes each complete line of the log after offset to add and
// returns the offset after the last one; a line the agent is still writing is
// left for the next call.
func tailLines(path string, offset int64, add func(line []byte)) (int64, error) {
	file, err := os.Open(path)
	if err != nil {
		return offset, err
	}
	defer file.Close()
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return offset, err
	}
	reader := bufio.NewReader(file)
	for {
		line, err := reader.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			return offset, nil
		}
		if err != nil {
			return offset, err
		}
		offset += int64(len(line))
		add(line)
	}
}

// sessionName is "app · opus-5-5", or "app" before the log names the model.
func sessionName(project, model string) string {
	if model == "" {
		return project
	}
	return project + " · " + model
}

// sessionModels shows the sessions with the same name, i.e. project and model,
// as one model each, made by status, in the order the names first appear.
func sessionModels[S interface{ name() string }](sessions []S, now time.Time,
	status func(name string, sessions []S, now time.Time) Model,
) []Model {
	var names []string
	groups := map[string][]S{}
	for _, session := range sessions {
		name := session.name()
		if groups[name] == nil {
			names = append(names, name)
		}
		groups[name] = append(groups[name], session)
	}
	models := make([]Model, 0, len(names))
	for _, name := range names {
		models = append(models, status(name, groups[name], now))
	}
	return models
}
