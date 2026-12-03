// Package llm reads what local LLM servers (oMLX, Ollama) and coding agents
// (Claude Code, Codex, Kiro) are doing: which models are loaded, which requests are
// prefilling or generating and how fast.
// Monitor polls every known server and skips the ones that are not running.
package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"syscall"
	"time"

	"github.com/toniarndt/llm-status/internal/errlog"
)

// requestTimeout keeps a hanging server from holding up the next poll. A busy
// oMLX can take over a second to answer, and the LLM loop has its own 2 seconds.
const requestTimeout = 1500 * time.Millisecond

// staleReadings is how many failed polls in a row still show a server's last
// state, so a server too busy to answer once does not drop out of the menu bar
// (which would also change the item's width and close an open menu).
const staleReadings = 3

// retryInterval is how often a server that is not running is probed again.
const retryInterval = 10 * time.Second

// Prefill is one request whose prompt is being processed.
type Prefill struct {
	Processed int     // tokens done so far; in the plain prefill phase cached ones included
	Total     int     // prompt tokens of the request; other phases count their own tokens; 0 when unknown (Ollama)
	Speed     float64 // tokens per second
	ETA       float64 // seconds left; 0 when unknown
}

// Progress is the processed share, 0–1.
func (p Prefill) Progress() float64 {
	if p.Total <= 0 {
		return 0
	}
	return min(float64(p.Processed)/float64(p.Total), 1)
}

// Generation is one request that is producing output tokens.
type Generation struct {
	Tokens int     // output tokens so far
	Speed  float64 // tokens per second
	// Time since the last output token; 0 when unknown. A long pause means
	// the request hangs, e.g. its client stopped reading or memory runs out.
	SinceLastToken time.Duration
	// Time since the turn started (the user's prompt, tool calls included),
	// or in Model.Finished the turn's whole duration; 0 when unknown. The
	// coding agents (Claude Code, Codex, Kiro) set it, as their logs give
	// neither tokens nor speed until the answer is done; oMLX sets the time
	// since the request started.
	Elapsed time.Duration
	// Speed of the newest long response in the coding agent's turn in progress
	// (Claude Code), known after each response; 0 before the first one.
	ResponseSpeed float64
}

// stallAfter is how long a generation may go without a token before it counts
// as stalled; a working model emits several per second.
const stallAfter = 10 * time.Second

// Stalled reports whether the request has not produced a token for a while.
func (g Generation) Stalled() bool {
	return g.SinceLastToken >= stallAfter
}

// Model is one loaded (or loading) model.
type Model struct {
	Name        string
	Size        uint64 // bytes in memory
	Loading     bool
	Waiting     int // queued requests
	Prefills    []Prefill
	Generations []Generation
	Idle        time.Duration // time since the last request; 0 when busy or unknown
	ExpiresIn   time.Duration // time until the server unloads it; 0 when unknown
	LastSpeed   float64       // tokens per second of the last answer while idle (Claude Code); 0 when unknown
	Sessions    int           // Claude Code sessions shown as this model; 0 for other servers
	Context     int           // tokens in the context of the session answered last (Claude Code) or of the largest request in progress (oMLX); 0 when unknown
	// ContextLimit is the most tokens the model's context holds (oMLX); 0 when unknown.
	ContextLimit int
	Credits      float64 // Kiro credits used by the sessions shown as this model; 0 for other servers
	// Finished is the turn that ended last, while idle (coding agents only):
	// Elapsed is its duration, Speed its own speed or 0 when too short to
	// measure or unknown. Zero when unknown or busy.
	Finished Generation
}

// Busy reports whether the model is working on a request.
func (m Model) Busy() bool {
	return len(m.Prefills) > 0 || len(m.Generations) > 0
}

// Server is the state of one LLM server.
type Server struct {
	Name   string // "oMLX 0.8.4", "Ollama"
	Live   bool   // reports live requests and speeds; Ollama only through its llama.cpp runners
	Models []Model
	// Requests is how many requests the server works on, including ones no
	// model reports yet (oMLX lists no activity while it reads a short
	// prompt); 0 when idle or unknown.
	Requests    int
	MemoryUsed  uint64 // bytes taken by models
	MemoryLimit uint64 // 0 when unlimited or unknown
	// MemoryPressure is the server's own verdict on its model memory: "" or
	// "ok", "soft" (it starts evicting) or "hard" (over its ceiling; requests stall).
	MemoryPressure string
	// Session totals; HasTotals is false for servers that do not report them.
	HasTotals          bool
	PromptTokens       uint64
	CompletionTokens   uint64
	CachedTokens       uint64
	CacheEfficiency    float64 // percent of prompt tokens served from the cache
	AvgPrefillSpeed    float64 // tokens per second
	AvgGenerationSpeed float64 // tokens per second
}

// Status is the state of all running servers; empty when none answers.
type Status struct {
	Servers []Server
}

// Models lists the models of all servers.
func (s Status) Models() []Model {
	var models []Model
	for _, server := range s.Servers {
		models = append(models, server.Models...)
	}
	return models
}

// Live reports whether any server reports live requests and speeds.
func (s Status) Live() bool {
	for _, server := range s.Servers {
		if server.Live {
			return true
		}
	}
	return false
}

// Working reports whether any server works on a request.
func (s Status) Working() bool {
	for _, server := range s.Servers {
		if server.Requests > 0 {
			return true
		}
	}
	return false
}

// GenerationSpeed sums the output speed of all generating requests.
func (s Status) GenerationSpeed() float64 {
	total := 0.0
	for _, model := range s.Models() {
		for _, generation := range model.Generations {
			if generation.Speed > 0 {
				total += generation.Speed
			} else {
				total += generation.ResponseSpeed
			}
		}
	}
	return total
}

// PrefillSpeed sums the prompt processing speed of all prefilling requests.
func (s Status) PrefillSpeed() float64 {
	total := 0.0
	for _, model := range s.Models() {
		for _, prefill := range model.Prefills {
			total += prefill.Speed
		}
	}
	return total
}

// PrefillTokens sums the prompt tokens of all prefilling requests: done so far
// and in total. total is 0 when any request does not know its prompt size;
// ok is false when nothing is prefilling.
func (s Status) PrefillTokens() (processed, total int, ok bool) {
	known := true
	for _, model := range s.Models() {
		for _, prefill := range model.Prefills {
			ok = true
			known = known && prefill.Total > 0
			processed += prefill.Processed
			total += prefill.Total
		}
	}
	if !known {
		total = 0
	}
	return processed, total, ok
}

// Generating reports whether any request is producing output.
func (s Status) Generating() bool {
	for _, model := range s.Models() {
		if len(model.Generations) > 0 {
			return true
		}
	}
	return false
}

// Loading reports whether any model is being loaded.
func (s Status) Loading() bool {
	for _, model := range s.Models() {
		if model.Loading {
			return true
		}
	}
	return false
}

// provider reads one kind of server.
type provider interface {
	read(ctx context.Context) (Server, error)
}

type probe struct {
	provider provider
	nextTry  time.Time
	errors   errlog.Logger
	last     *Server // last good reading
	failures int     // failed polls since then
}

// Monitor polls all known servers. The zero value is not usable; call NewMonitor.
type Monitor struct {
	probes []*probe
}

// NewMonitor watches oMLX and Ollama at their configured addresses, and the
// session logs of Claude Code, Codex and Kiro.
func NewMonitor() *Monitor {
	return &Monitor{probes: []*probe{
		{provider: newOMLX()},
		{provider: newOllama()},
		{provider: newClaudeCode()},
		{provider: newCodex()},
		{provider: newKiro()},
	}}
}

// Read asks all servers at once. A server that is not running is left out and
// only probed again after retryInterval, so an idle Mac does not poll it.
func (m *Monitor) Read() Status {
	now := time.Now()
	servers := make([]*Server, len(m.probes))
	var wait sync.WaitGroup
	for i, p := range m.probes {
		if now.Before(p.nextTry) {
			continue
		}
		wait.Add(1)
		go func() {
			defer wait.Done()
			ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
			defer cancel()
			server, err := p.provider.read(ctx)
			// A server that is not running is normal, not an error worth logging.
			if err != nil && notRunning(err) {
				p.nextTry = now.Add(retryInterval)
				p.last, p.failures = nil, 0
				return
			}
			p.errors.Report(err)
			if err != nil {
				p.failures++
				if p.last != nil && p.failures <= staleReadings {
					servers[i] = p.last
				}
				return
			}
			p.last, p.failures = &server, 0
			servers[i] = &server
		}()
	}
	wait.Wait()
	var status Status
	for _, server := range servers {
		if server != nil {
			status.Servers = append(status.Servers, *server)
		}
	}
	return status
}

func notRunning(err error) bool {
	var dnsError *net.DNSError
	return errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, errNotInstalled) || errors.Is(err, errNotRunning) || errors.As(err, &dnsError)
}

// errNotInstalled marks a server whose configuration is missing.
var errNotInstalled = errors.New("not installed")

// getJSON fetches url and decodes the response into target; apiKey may be empty.
func getJSON(ctx context.Context, client *http.Client, url, apiKey string, target any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	if apiKey != "" {
		request.Header.Set("Authorization", "Bearer "+apiKey)
	}
	return doJSON(client, request, target)
}

// postJSON sends body as JSON to url and decodes the response into target.
func postJSON(ctx context.Context, client *http.Client, url string, body, target any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(data))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	return doJSON(client, request, target)
}

func doJSON(client *http.Client, request *http.Request, target any) error {
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		// The body may echo request details; the status code is enough.
		return fmt.Errorf("HTTP %d", response.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(response.Body, 4<<20)).Decode(target)
}
