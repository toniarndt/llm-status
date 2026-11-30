package llm

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/toniarndt/llm-status/internal/errlog"
)

// ollama reads an Ollama server. Its API lists the loaded models (/api/ps) but
// has no live request or speed data. That comes from the llama.cpp server
// (llama-server) Ollama runs per model: its /slots shows the requests in flight.
type ollama struct {
	client  *http.Client
	baseURL string
	// findRunners lists the local llama-server runners; nil when Ollama is not
	// on this Mac. Replaced in tests.
	findRunners func() ([]llamaServer, error)
	blobPaths   map[string]string                  // GGUF path by model name and digest, from /api/show
	samples     map[llamaServer]map[int]slotSample // last /slots poll per runner
	// errors logs runner failures; they only cost the live data, not the read.
	errors errlog.Logger
}

func newOllama() *ollama {
	o := &ollama{client: &http.Client{}, baseURL: ollamaBaseURL(os.Getenv("OLLAMA_HOST"))}
	// The runners of an Ollama on another machine are not visible from here.
	if loopbackURL(o.baseURL) {
		o.findRunners = findLlamaServers
	}
	return o
}

// loopbackURL reports whether raw points at this Mac.
func loopbackURL(raw string) bool {
	address, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := address.Hostname()
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}

// ollamaBaseURL turns OLLAMA_HOST ("", "0.0.0.0", "host:port", "[::1]:port",
// "http://host:port") into the URL to poll. It mirrors the scheme, host and port
// defaults of Ollama's own client but drops any path; a wildcard address is
// reached over loopback, and an invalid port falls back to the default.
func ollamaBaseURL(value string) string {
	scheme, hostPort, ok := strings.Cut(strings.TrimSpace(value), "://")
	port := "11434"
	switch {
	case !ok:
		scheme, hostPort = "http", scheme
	case scheme == "http":
		port = "80"
	case scheme == "https":
		port = "443"
	}
	hostPort, _, _ = strings.Cut(hostPort, "/")
	host, explicitPort, err := net.SplitHostPort(hostPort)
	if err == nil {
		if number, err := strconv.ParseUint(explicitPort, 10, 16); err == nil && number > 0 {
			port = explicitPort
		}
	} else {
		host = strings.Trim(hostPort, "[]")
	}
	if ip := net.ParseIP(host); host == "" || ip != nil && ip.IsUnspecified() {
		host = "127.0.0.1"
	}
	return scheme + "://" + net.JoinHostPort(host, port)
}

type ollamaProcesses struct {
	Models []struct {
		Name      string    `json:"name"`
		Digest    string    `json:"digest"`
		Size      uint64    `json:"size"`
		ExpiresAt time.Time `json:"expires_at"`
		Runner    string    `json:"runner"` // "llamacpp" for models served by llama-server
	} `json:"models"`
}

func (o *ollama) read(ctx context.Context) (Server, error) {
	var processes ollamaProcesses
	if err := getJSON(ctx, o.client, o.baseURL+"/api/ps", "", &processes); err != nil {
		return Server{}, fmt.Errorf("ollama: %w", err)
	}
	server := ollamaServer(processes, time.Now())
	o.errors.Report(o.addActivity(ctx, &server, processes))
	return server, nil
}

// addActivity adds the live requests of each model whose runner answers and
// marks the server live if any does, or if no model is loaded. A failing runner only loses its own model's
// activity; all failures come back joined.
func (o *ollama) addActivity(ctx context.Context, server *Server, processes ollamaProcesses) error {
	if o.findRunners == nil {
		return nil
	}
	// Nothing loaded, so no activity can be missed: live like oMLX without a model.
	if len(processes.Models) == 0 {
		server.Live = true
		o.samples = nil
		return nil
	}
	paths, pathsErr := o.modelBlobPaths(ctx, processes)
	if !hasPath(paths) {
		o.samples = nil
		return pathsErr
	}
	runners, err := o.findRunners()
	if err != nil {
		return errors.Join(pathsErr, fmt.Errorf("ollama runners: %w", err))
	}
	errs := []error{pathsErr}
	samples := map[llamaServer]map[int]slotSample{}
	for i, path := range paths {
		if path == "" {
			continue
		}
		model := &server.Models[i]
		runner, ok := runnerFor(runners, path)
		if !ok {
			errs = append(errs, fmt.Errorf("ollama: no llama-server runner for %s", model.Name))
			continue
		}
		var slots []llamaSlot
		// Always loopback, whatever the runner was started with.
		slotsURL := fmt.Sprintf("http://127.0.0.1:%d/slots", runner.Port)
		if err := getJSON(ctx, o.client, slotsURL, "", &slots); err != nil {
			errs = append(errs, fmt.Errorf("ollama runner of %s: %w", model.Name, err))
			continue
		}
		*model, samples[runner] = addLlamaSlots(*model, slots, o.samples[runner], time.Now())
		server.Live = true
	}
	o.samples = samples
	return errors.Join(errs...)
}

func hasPath(paths []string) bool {
	for _, path := range paths {
		if path != "" {
			return true
		}
	}
	return false
}

func runnerFor(runners []llamaServer, path string) (llamaServer, bool) {
	for _, runner := range runners {
		if runner.Model == path {
			return runner, true
		}
	}
	return llamaServer{}, false
}

// modelBlobPaths returns the GGUF path of each llama.cpp model in processes ("" for
// the others and on failure). /api/show is only asked for models not seen
// before, as its answer is large and the path is fixed per digest.
func (o *ollama) modelBlobPaths(ctx context.Context, processes ollamaProcesses) ([]string, error) {
	paths := make([]string, len(processes.Models))
	known := map[string]string{}
	var errs []error
	for i, m := range processes.Models {
		if m.Runner != "llamacpp" {
			continue
		}
		key := m.Name + "@" + m.Digest
		path, ok := o.blobPaths[key]
		if !ok {
			var err error
			if path, err = o.showBlobPath(ctx, m.Name); err != nil {
				errs = append(errs, err)
				continue
			}
		}
		known[key] = path
		paths[i] = path
	}
	o.blobPaths = known
	return paths, errors.Join(errs...)
}

func (o *ollama) showBlobPath(ctx context.Context, name string) (string, error) {
	var show struct {
		Modelfile string `json:"modelfile"`
	}
	if err := postJSON(ctx, o.client, o.baseURL+"/api/show", map[string]string{"model": name}, &show); err != nil {
		return "", fmt.Errorf("ollama show %s: %w", name, err)
	}
	path, ok := modelfileFrom(show.Modelfile)
	if !ok {
		return "", fmt.Errorf("ollama show %s: no FROM line in the modelfile", name)
	}
	return path, nil
}

// modelfileFrom returns the argument of the first FROM line; for a pulled model
// that is its GGUF blob, the path llama-server gets as --model.
func modelfileFrom(modelfile string) (string, bool) {
	for line := range strings.Lines(modelfile) {
		if path, ok := strings.CutPrefix(line, "FROM "); ok {
			return strings.TrimSpace(path), true
		}
	}
	return "", false
}

func ollamaServer(processes ollamaProcesses, now time.Time) Server {
	server := Server{Name: "Ollama"}
	for _, m := range processes.Models {
		model := Model{Name: m.Name, Size: m.Size}
		// Models kept loaded forever report an expiry far in the future.
		if left := m.ExpiresAt.Sub(now); left > 0 && left < 365*24*time.Hour {
			model.ExpiresIn = left
		}
		server.MemoryUsed += m.Size
		server.Models = append(server.Models, model)
	}
	return server
}
