package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Built from the oMLX source (omlx/prefill_progress.py, engine_pool.py): one
// model prefilling and generating, one idle.
const omlxActivityJSON = `{"active_models": {"memory_pressure": {"enabled": true, "pressure_level": "hard"}, "models": [
	{"id": "Qwen3.8-27B", "actual_size": 17613889360, "estimated_size": 18393304412,
	 "is_loading": false, "waiting_requests": 1, "idle_seconds": 5.0, "ttl_remaining_seconds": null,
	 "prefilling": [{"request_id": "a", "processed": 500, "total": 1000, "speed": 6800.5, "eta": 0.1,
	                 "phase": "prefill", "prompt_tokens": 3000, "cached_tokens": 2000}],
	 "generating": [{"request_id": "b", "generated_tokens": 412, "tokens_per_second": 65.2,
	                 "elapsed_seconds": 12.5, "prompt_tokens": 9000},
	                {"request_id": "c", "generated_tokens": 1, "tokens_per_second": null}]},
	{"id": "bge-m3", "actual_size": 0, "estimated_size": 1192331919, "is_loading": false,
	 "waiting_requests": 0, "idle_seconds": 606.1, "ttl_remaining_seconds": 120,
	 "prefilling": [], "generating": []}
]}}`

const omlxStatusJSON = `{"version": "0.8.4", "active_requests": 4, "model_memory_used": 19585636331, "model_memory_max": 33285996544,
	"total_prompt_tokens": 2891739, "total_completion_tokens": 220174, "total_cached_tokens": 165205,
	"cache_efficiency": 5.7, "avg_prefill_tps": 6815.7, "avg_generation_tps": 65.5}`

func TestOMLXRead(t *testing.T) {
	const key = "test-key"
	modelLists := 0
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+key {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/status":
			fmt.Fprint(w, omlxStatusJSON)
		case "/admin/api/activity":
			fmt.Fprint(w, omlxActivityJSON)
		case "/v1/models":
			modelLists++
			fmt.Fprint(w, `{"data": [{"id": "Qwen3.8-27B", "max_model_len": 32768}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer backend.Close()
	address, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(address.Port())
	if err != nil {
		t.Fatal(err)
	}
	settings := filepath.Join(t.TempDir(), "settings.json")
	data, err := json.Marshal(map[string]any{"server": map[string]any{"port": port}, "auth": map[string]any{"api_key": key}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, data, 0o600); err != nil {
		t.Fatal(err)
	}

	o := &omlx{client: backend.Client(), settingsPath: func() (string, error) { return settings, nil }}
	server, err := o.read(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if server.Name != "oMLX 0.8.4" || !server.Live || !server.HasTotals || server.CacheEfficiency != 5.7 || server.MemoryLimit != 33285996544 || server.MemoryPressure != "hard" {
		t.Errorf("server = %+v", server)
	}
	if len(server.Models) != 2 {
		t.Fatalf("models = %d, want 2", len(server.Models))
	}
	busy := server.Models[0]
	if busy.Waiting != 1 || busy.Idle != 0 || len(busy.Generations) != 2 || busy.Generations[1].Speed != 0 {
		t.Errorf("busy model = %+v", busy)
	}
	// 2000 cached + half of the 1000 uncached tokens, out of 3000.
	if p := busy.Prefills[0]; p.Processed != 2500 || p.Total != 3000 || p.Speed != 6800.5 {
		t.Errorf("prefill = %+v, want 2500/3000", p)
	}
	// One request is counted that no model lists (a short prompt being read).
	if server.Requests != 4 {
		t.Errorf("Requests = %d, want 4", server.Requests)
	}
	if elapsed := busy.Generations[0].Elapsed; elapsed != 12500*time.Millisecond {
		t.Errorf("Elapsed = %v, want 12.5s", elapsed)
	}
	// The largest request: 9000 prompt tokens and the 412 written so far.
	if busy.Context != 9412 || busy.ContextLimit != 32768 {
		t.Errorf("context = %d/%d, want 9412/32768", busy.Context, busy.ContextLimit)
	}
	idle := server.Models[1]
	if idle.Size != 1192331919 || idle.Idle.Round(time.Second) != 606*time.Second || idle.ExpiresIn != 2*time.Minute {
		t.Errorf("idle model = %+v", idle)
	}
	// bge-m3 is not in the list; it must not make every poll ask again.
	if idle.Context != 0 || idle.ContextLimit != 0 {
		t.Errorf("idle context = %d/%d, want 0/0", idle.Context, idle.ContextLimit)
	}
	if _, err := o.read(context.Background()); err != nil {
		t.Fatal(err)
	}
	if modelLists != 1 {
		t.Errorf("/v1/models asked %d times in two polls, want 1", modelLists)
	}

	t.Run("wrong key", func(t *testing.T) {
		data, err := json.Marshal(map[string]any{"server": map[string]any{"port": port}, "auth": map[string]any{"api_key": "wrong"}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(settings, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := o.read(context.Background()); err == nil || notRunning(err) {
			t.Errorf("err = %v, want a logged HTTP error", err)
		}
	})
	t.Run("not installed", func(t *testing.T) {
		missing := &omlx{client: backend.Client(), settingsPath: func() (string, error) { return filepath.Join(t.TempDir(), "none.json"), nil }}
		if _, err := missing.read(context.Background()); !errors.Is(err, errNotInstalled) {
			t.Errorf("err = %v, want errNotInstalled", err)
		}
	})
}

// SpecPrefill phases count other tokens than the prompt, so they are not
// mapped onto the prompt size.
func TestOMLXServerOtherPhase(t *testing.T) {
	var activity omlxActivity
	err := json.Unmarshal([]byte(`{"active_models": {"models": [{"id": "a", "prefilling": [
		{"processed": 40, "total": 100, "phase": "score", "prompt_tokens": 3000, "cached_tokens": 2000}]}]}}`), &activity)
	if err != nil {
		t.Fatal(err)
	}
	server := omlxServer(omlxStatus{}, activity)
	if len(server.Models) != 1 || len(server.Models[0].Prefills) != 1 {
		t.Fatalf("server = %+v, want one prefill", server)
	}
	if p := server.Models[0].Prefills[0]; p.Processed != 40 || p.Total != 100 {
		t.Errorf("prefill = %+v, want 40/100", p)
	}
}

func TestOMLXSettingsPath(t *testing.T) {
	tests := []struct {
		name      string
		bootstrap string // base-path file content; empty leaves the file out
		want      string // relative to home
	}{
		{"no bootstrap file", "", ".omlx/settings.json"},
		{"bootstrap file", "~/models/omlx\n", "models/omlx/settings.json"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("OMLX_BASE_PATH", "")
			if test.bootstrap != "" {
				writeBootstrap(t, home, test.bootstrap)
			}
			got, err := omlxSettingsPath()
			if err != nil {
				t.Fatal(err)
			}
			if want := filepath.Join(home, test.want); got != want {
				t.Errorf("omlxSettingsPath() = %q, want %q", got, want)
			}
		})
	}
	// Falling back to ~/.omlx would hide why oMLX is never shown.
	t.Run("unreadable bootstrap file", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("OMLX_BASE_PATH", "")
		if err := os.MkdirAll(filepath.Join(home, "Library", "Application Support", "oMLX", "base-path"), 0o700); err != nil {
			t.Fatal(err)
		}
		if path, err := omlxSettingsPath(); err == nil {
			t.Errorf("omlxSettingsPath() = %q, want an error", path)
		}
	})
}

func writeBootstrap(t *testing.T, home, content string) {
	t.Helper()
	dir := filepath.Join(home, "Library", "Application Support", "oMLX")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "base-path"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestNotRunning(t *testing.T) {
	t.Run("connection refused", func(t *testing.T) {
		// A port nobody listens on: closed right after it was picked.
		listener := httptest.NewServer(http.NotFoundHandler())
		address := listener.URL
		listener.Close()
		err := getJSON(context.Background(), http.DefaultClient, address, "", &struct{}{})
		if !notRunning(err) {
			t.Errorf("notRunning(%v) = false, want true", err)
		}
	})
	// An OLLAMA_HOST that does not resolve is a server that is not there.
	t.Run("unknown host", func(t *testing.T) {
		err := fmt.Errorf("ollama: %w", &net.DNSError{Err: "no such host", Name: "box.lan", IsNotFound: true})
		if !notRunning(err) {
			t.Errorf("notRunning(%v) = false, want true", err)
		}
	})
}

func TestOllamaBaseURL(t *testing.T) {
	tests := []struct {
		host string
		want string
	}{
		{"", "http://127.0.0.1:11434"},
		{"0.0.0.0", "http://127.0.0.1:11434"},
		{"0.0.0.0:9999", "http://127.0.0.1:9999"},
		{"localhost:8080", "http://localhost:8080"},
		{"https://box.lan:11434/", "https://box.lan:11434"},
		// Like Ollama's own client: an explicit scheme defaults to its standard port.
		{"http://localhost", "http://localhost:80"},
		{"https://box.lan", "https://box.lan:443"},
		{"::1", "http://[::1]:11434"},
		{"[::1]:8080", "http://[::1]:8080"},
		{"[::]:9999", "http://127.0.0.1:9999"},
		{"::", "http://127.0.0.1:11434"},
		// An invalid port falls back to the default instead of a broken URL.
		{"localhost:abc", "http://localhost:11434"},
		{"localhost:99999", "http://localhost:11434"},
		{"localhost:0", "http://localhost:11434"},
		{"localhost:", "http://localhost:11434"},
		{"https://box.lan:abc", "https://box.lan:443"},
	}
	for _, test := range tests {
		t.Run(test.host, func(t *testing.T) {
			if got := ollamaBaseURL(test.host); got != test.want {
				t.Errorf("ollamaBaseURL(%q) = %q, want %q", test.host, got, test.want)
			}
		})
	}
}

func TestOllamaServer(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	var processes ollamaProcesses
	err := json.Unmarshal([]byte(`{"models": [
		{"name": "llama3:8b", "size": 6000000000, "size_vram": 6000000000, "expires_at": "2026-11-29T12:04:00Z"},
		{"name": "qwen:7b", "size": 5000000000, "expires_at": "2318-01-01T00:00:00Z"}]}`), &processes)
	if err != nil {
		t.Fatal(err)
	}
	server := ollamaServer(processes, now)
	if server.MemoryUsed != 11_000_000_000 || len(server.Models) != 2 {
		t.Fatalf("server = %+v", server)
	}
	if server.Models[0].ExpiresIn != 4*time.Minute || server.Models[1].ExpiresIn != 0 {
		t.Errorf("expiry = %v, %v; want 4m, 0 (kept forever)", server.Models[0].ExpiresIn, server.Models[1].ExpiresIn)
	}
}

// Two llama.cpp models (one with a runner, one without) and one on another engine.
const ollamaPSJSON = `{"models": [
	{"name": "llama3.2:1b", "digest": "baf6", "size": 1518778449, "runner": "llamacpp"},
	{"name": "qwen:7b", "digest": "c0de", "size": 5000000000, "runner": "llamacpp"},
	{"name": "gemma3:4b", "digest": "9e44", "size": 4000000000, "runner": "ollama"}]}`

const llamaBlob = "/Users/me/.ollama/models/blobs/sha256-7470"

// fakeOllama serves /api/ps and /api/show; it counts the /api/show calls.
func fakeOllama(t *testing.T, shows *atomic.Int32) *httptest.Server {
	t.Helper()
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ps":
			fmt.Fprint(w, ollamaPSJSON)
		case "/api/show":
			shows.Add(1)
			var request struct {
				Model string `json:"model"`
			}
			if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&request) != nil {
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			blob := map[string]string{"llama3.2:1b": llamaBlob, "qwen:7b": "/Users/me/.ollama/models/blobs/sha256-c0de"}[request.Model]
			fmt.Fprintf(w, `{"modelfile": "# Modelfile generated by \"ollama show\"\n# FROM %s\nFROM %s\nPARAMETER stop x\n"}`, request.Model, blob)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(backend.Close)
	return backend
}

// fakeRunner serves /slots of one generating request whose output grows by 100
// tokens per call; it answers with status until that is 200.
func fakeRunner(t *testing.T, status int) llamaServer {
	t.Helper()
	var calls atomic.Int32
	runner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/slots" || status != http.StatusOK {
			http.Error(w, "failed", status)
			return
		}
		decoded := 100 * calls.Add(1)
		fmt.Fprintf(w, `[{"id": 0, "is_processing": true, "id_task": 16, "n_prompt_tokens_processed": 14,
			"n_prompt_tokens_cache": 0, "next_token": [{"n_decoded": %d}]}]`, decoded)
	}))
	t.Cleanup(runner.Close)
	address, err := url.Parse(runner.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(address.Port())
	if err != nil {
		t.Fatal(err)
	}
	return llamaServer{Port: port, Model: llamaBlob}
}

func TestOllamaRead(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	t.Run("live runner", func(t *testing.T) {
		var shows atomic.Int32
		backend := fakeOllama(t, &shows)
		runner := fakeRunner(t, http.StatusOK)
		o := &ollama{client: backend.Client(), baseURL: backend.URL, findRunners: func() ([]llamaServer, error) {
			return []llamaServer{runner}, nil
		}}
		first, err := o.read(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if !first.Live || len(first.Models) != 3 || len(first.Models[0].Generations) != 1 ||
			first.Models[0].Generations[0] != (Generation{Tokens: 100}) {
			t.Fatalf("first read = %+v, want live with 100 tokens and no speed yet", first)
		}
		// qwen:7b has no runner: it shows without activity and is logged.
		if first.Models[1].Busy() || first.Models[2].Busy() || !strings.Contains(logged.String(), "no llama-server runner for qwen:7b") {
			t.Errorf("models = %+v, log = %q", first.Models, logged.String())
		}
		second, err := o.read(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if generations := second.Models[0].Generations; len(generations) != 1 || generations[0].Tokens != 200 || generations[0].Speed <= 0 {
			t.Errorf("second read generations = %+v, want 200 tokens with a speed from the delta", generations)
		}
		// Only the two llama.cpp models, once each: the blob paths are cached.
		if got := shows.Load(); got != 2 {
			t.Errorf("/api/show calls = %d, want 2", got)
		}
	})

	failing := fakeRunner(t, http.StatusInternalServerError)
	tests := []struct {
		name        string
		findRunners func() ([]llamaServer, error)
		wantLog     string
	}{
		{"runner discovery fails", func() ([]llamaServer, error) { return nil, errors.New("sysctl failed") }, "ollama runners: sysctl failed"},
		{"slots fail", func() ([]llamaServer, error) { return []llamaServer{failing}, nil }, "ollama runner of llama3.2:1b: HTTP 500"},
		// An Ollama on another machine: its runners are not visible.
		{"remote", nil, ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			logged.Reset()
			var shows atomic.Int32
			backend := fakeOllama(t, &shows)
			o := &ollama{client: backend.Client(), baseURL: backend.URL, findRunners: test.findRunners}
			server, err := o.read(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if server.Live || len(server.Models) != 3 || server.Models[0].Busy() {
				t.Errorf("server = %+v, want the /api/ps models without live data", server)
			}
			if !strings.Contains(logged.String(), test.wantLog) {
				t.Errorf("log = %q, want %q", logged.String(), test.wantLog)
			}
		})
	}
}

// Without a loaded model a local Ollama misses no activity, so it counts as
// live like oMLX; a remote one cannot see its runners and does not.
func TestOllamaReadNoModel(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"models": []}`)
	}))
	t.Cleanup(backend.Close)
	noRunners := func() ([]llamaServer, error) { return nil, nil }
	tests := []struct {
		name        string
		findRunners func() ([]llamaServer, error)
		wantLive    bool
	}{
		{"local", noRunners, true},
		{"remote", nil, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			o := &ollama{client: backend.Client(), baseURL: backend.URL, findRunners: test.findRunners}
			server, err := o.read(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if server.Live != test.wantLive {
				t.Errorf("Live = %v, want %v", server.Live, test.wantLive)
			}
		})
	}
}

func TestModelfileFrom(t *testing.T) {
	tests := []struct {
		name      string
		modelfile string
		want      string
		wantOK    bool
	}{
		{"pulled model", "# Modelfile generated by \"ollama show\"\n# FROM llama3.2:1b\nFROM /blobs/sha256-7470\r\nTEMPLATE x\n", "/blobs/sha256-7470", true},
		{"path with spaces", "FROM /Volumes/My Disk/blobs/sha256-7470", "/Volumes/My Disk/blobs/sha256-7470", true},
		{"no FROM line", "# FROM llama3.2:1b\nTEMPLATE x\n", "", false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, ok := modelfileFrom(test.modelfile)
			if got != test.want || ok != test.wantOK {
				t.Errorf("modelfileFrom() = %q, %v; want %q, %v", got, ok, test.want, test.wantOK)
			}
		})
	}
}

func TestLoopbackURL(t *testing.T) {
	tests := []struct {
		url  string
		want bool
	}{
		{"http://127.0.0.1:11434", true},
		{"http://localhost:8080", true},
		{"http://[::1]:11434", true},
		{"https://box.lan:443", false},
		{"http://192.168.1.5:11434", false},
	}
	for _, test := range tests {
		t.Run(test.url, func(t *testing.T) {
			if got := loopbackURL(test.url); got != test.want {
				t.Errorf("loopbackURL(%q) = %v, want %v", test.url, got, test.want)
			}
		})
	}
}

func TestStatusAggregates(t *testing.T) {
	status := Status{Servers: []Server{{Models: []Model{
		{Prefills: []Prefill{{Processed: 100, Total: 400, Speed: 1000}}},
		{Prefills: []Prefill{{Processed: 100, Total: 100, Speed: 500}}, Generations: []Generation{{Speed: 40}, {Speed: 20}}},
		// A coding agent: the speed of its turn's newest response.
		{Generations: []Generation{{Elapsed: time.Minute, ResponseSpeed: 30}}},
	}}}}
	if got := status.PrefillSpeed(); got != 1500 {
		t.Errorf("PrefillSpeed() = %v, want 1500", got)
	}
	if got := status.GenerationSpeed(); got != 90 {
		t.Errorf("GenerationSpeed() = %v, want 90", got)
	}
	if processed, total, ok := status.PrefillTokens(); !ok || processed != 200 || total != 500 {
		t.Errorf("PrefillTokens() = %v, %v, %v; want 200, 500, true", processed, total, ok)
	}
	if _, _, ok := (Status{}).PrefillTokens(); ok {
		t.Error("PrefillTokens() of an idle status reports a prefill")
	}
	// One request with an unknown prompt size makes the combined total unknown.
	unknown := Status{Servers: []Server{{Models: []Model{{Prefills: []Prefill{{Processed: 100, Total: 400}, {Processed: 50}}}}}}}
	if processed, total, ok := unknown.PrefillTokens(); !ok || processed != 150 || total != 0 {
		t.Errorf("PrefillTokens() = %v, %v, %v; want 150, 0, true", processed, total, ok)
	}
}

// countingProvider fails every read with err and counts the reads.
type countingProvider struct {
	err   error
	reads int
}

func (c *countingProvider) read(context.Context) (Server, error) {
	c.reads++
	return Server{}, c.err
}

func TestMonitorRetry(t *testing.T) {
	tests := []struct {
		name      string
		err       error
		wantReads int
	}{
		// A server that is not running is only probed again after retryInterval.
		{"not running waits", errNotInstalled, 1},
		// A slow or failing server is asked again on the next update, so its
		// block does not vanish for retryInterval after one slow answer.
		{"other error retries", context.DeadlineExceeded, 2},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			provider := &countingProvider{err: test.err}
			monitor := &Monitor{probes: []*probe{{provider: provider}}}
			monitor.Read()
			monitor.Read()
			if provider.reads != test.wantReads {
				t.Errorf("reads = %d, want %d", provider.reads, test.wantReads)
			}
		})
	}
}

// fakeProvider answers with the next error from errs, or with server when it is nil.
type fakeProvider struct {
	server Server
	errs   []error
}

func (f *fakeProvider) read(context.Context) (Server, error) {
	err := f.errs[0]
	f.errs = f.errs[1:]
	return f.server, err
}

// A busy server that misses a few polls keeps its last state, so the menu bar
// column does not flicker; after staleReadings misses it drops out.
func TestMonitorKeepsStaleReadings(t *testing.T) {
	timeout := context.DeadlineExceeded
	fake := &fakeProvider{server: Server{Name: "oMLX"}, errs: []error{nil, timeout, timeout, timeout, timeout, nil}}
	monitor := &Monitor{probes: []*probe{{provider: fake}}}
	want := []int{1, 1, 1, 1, 0, 1}
	for i, servers := range want {
		if got := len(monitor.Read().Servers); got != servers {
			t.Errorf("poll %d: %d servers, want %d", i, got, servers)
		}
	}
}
