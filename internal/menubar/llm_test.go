package menubar

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/toniarndt/llm-status/internal/llm"
)

func lineText(line footerLine) string {
	texts := make([]string, len(line.Parts))
	for i, part := range line.Parts {
		texts[i] = part.Text
	}
	return strings.Join(texts, " · ")
}

// llmFooterTexts is the footer as text, without tones.
func llmFooterTexts(graph menuGraph) []string {
	var texts []string
	for _, line := range graph.Footer {
		texts = append(texts, lineText(line))
	}
	return texts
}

// columnTexts writes columns as "label/value/tone" for compact expectations.
func columnTexts(columns []llmColumn) []string {
	texts := make([]string, len(columns))
	for i, column := range columns {
		texts[i] = column.Label + "/" + column.Value + "/" + column.Tone
	}
	return texts
}

// The column keeps the width of the widest value it can show, so it neither
// jumps while the numbers change nor leaves a gap after a short value.
func TestLLMBarColumnReserve(t *testing.T) {
	server := func(model llm.Model) llm.Status {
		return llm.Status{Servers: []llm.Server{{Name: "Ollama", Live: true, Models: []llm.Model{model}}}}
	}
	tests := []struct {
		name   string
		status llm.Status
		want   []string
	}{
		{"writing with a token count", server(llm.Model{Name: "llama3.2:1b", Generations: []llm.Generation{{Tokens: 523, Speed: 174}}}), []string{"GEN 9.9K 999t/s"}},
		{"reading a prompt", server(llm.Model{Name: "llama3.2:1b", Prefills: []llm.Prefill{{Processed: 1556}}}), []string{"GEN 9.9K 999t/s"}},
		{"claude code session without a token count", server(llm.Model{Name: "cc-test · haiku-5-5", Generations: []llm.Generation{{Elapsed: 42 * time.Second}}}), []string{"GEN 999t/s"}},
		{"loading", server(llm.Model{Name: "llama3.2:1b", Loading: true}), []string{"load"}},
		{"idle", server(llm.Model{Name: "llama3.2:1b"}), []string{"idle"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := llmBarColumns(test.status, time.Unix(0, 0))[0].Reserve; !slices.Equal(got, test.want) {
				t.Errorf("Reserve = %q, want %q", got, test.want)
			}
		})
	}
}

func TestLLMBarColumns(t *testing.T) {
	server := func(models ...llm.Model) llm.Status {
		return llm.Status{Servers: []llm.Server{{Name: "oMLX", Live: true, Models: models}}}
	}
	writing := func(name string, tokens int, speed float64) llm.Model {
		return llm.Model{Name: name, Generations: []llm.Generation{{Tokens: tokens, Speed: speed}}}
	}
	stalled := llm.Model{Name: "Qwen3.8-27B-oQ4e-mtp", Generations: []llm.Generation{{Tokens: 2509, SinceLastToken: time.Minute}}}
	tests := []struct {
		name   string
		status llm.Status
		want   []string
	}{
		{"no server", llm.Status{}, []string{"LLM/off/"}},
		{"no model loaded", server(), []string{"LLM/–/"}},
		// Without live data a loaded model may be busy, so it must not claim "idle".
		{"no live data", llm.Status{Servers: []llm.Server{{Name: "Ollama", Models: []llm.Model{{Name: "a"}}}}}, []string{"LLM/on/"}},
		{"idle", server(llm.Model{Name: "a"}), []string{"LLM/idle/"}},
		{"loading", server(llm.Model{Name: "Qwen3.8-27B-oQ4e-mtp", Loading: true}), []string{"Qwen3.8-27B/load/yellow"}},
		{"tokens and speed of the fastest request", server(llm.Model{Name: "Qwen3.8-27B-oQ4e-mtp", Generations: []llm.Generation{
			{Tokens: 80, Speed: 20}, {Tokens: 2509, Speed: 65.4},
		}}), []string{"Qwen3.8-27B/GEN 2.5K 65t/s/green"}},
		// The first reading of an Ollama request has no speed yet.
		{"speed not measured yet", server(writing("a", 10, 0)), []string{"a/GEN 10/green"}},
		// Claude Code: the session's model names the column; while it writes only
		// the request's time so far is known.
		{"claude code session", server(llm.Model{Name: "mac-status · opus-5-5", Sessions: 1, Generations: []llm.Generation{{Elapsed: 42 * time.Second}}}),
			[]string{"opus-5-5/GEN 42s/green"}},
		{"claude code session, long request", server(llm.Model{Name: "mac-status · opus-5-5", Sessions: 1, Generations: []llm.Generation{{Elapsed: 3*time.Minute + 20*time.Second}}}),
			[]string{"opus-5-5/GEN 3m/green"}},
		// "…" would look cut off; a dash says there is no value yet, like "LLM/–".
		// Before its first answer a session's model is unknown: "LLM", not the project.
		{"claude code session, nothing known yet", server(llm.Model{Name: "cc-test", Sessions: 1, Generations: []llm.Generation{{}}}), []string{"LLM/GEN –/green"}},
		// Ollama does not know the prompt size while it reads it: show the tokens done.
		{"prefill size unknown", server(llm.Model{Name: "llama3:8b", Prefills: []llm.Prefill{{Processed: 1556}}}), []string{"llama3:8b/PP 1.6K/green"}},
		{"stalled", server(stalled), []string{"Qwen3.8-27B/GEN 2.5K stalled/yellow"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := columnTexts(llmBarColumns(test.status, time.Unix(0, 0))); !slices.Equal(got, test.want) {
				t.Errorf("llmBarColumns() = %q, want %q", got, test.want)
			}
		})
	}
}

// Two working models get a column each, most important first. With more, the
// two columns page through all of them every rotateEvery, each label with its
// place, and keep the width of all, so the menu bar item stays narrow enough
// not to be hidden by macOS and does not jump.
func TestLLMBarColumnsRotate(t *testing.T) {
	writing := func(name string, tokens int, speed float64) llm.Model {
		return llm.Model{Name: name, Generations: []llm.Generation{{Tokens: tokens, Speed: speed}}}
	}
	prefilling := llm.Model{Name: "mlx-community/Llama-3.2-1B-4bit", Prefills: []llm.Prefill{{Processed: 31_000, Total: 77_000}}}
	stalled := llm.Model{Name: "Qwen3.8-27B-oQ4e-mtp", Generations: []llm.Generation{{Tokens: 2509, SinceLastToken: time.Minute}}}
	turn := func(i int) time.Time { return time.Unix(0, 0).Add(time.Duration(i) * rotateEvery) }
	tests := []struct {
		name   string
		models []llm.Model
		want   [][]string // per turn
	}{
		{"two models stay", []llm.Model{writing("gemma-4-31B-it", 1200, 30), prefilling}, [][]string{
			{"Llama-3.2-1B/PP 40% 31K/77K/green", "gemma-4-31B/GEN 1.2K 30t/s/green"},
			{"Llama-3.2-1B/PP 40% 31K/77K/green", "gemma-4-31B/GEN 1.2K 30t/s/green"},
		}},
		{"three models take turns", []llm.Model{writing("gemma-4-31B-it", 1200, 30), stalled, prefilling}, [][]string{
			{"Llama-3.2-1B 1/3/PP 40% 31K/77K/green", "gemma-4-31B 2/3/GEN 1.2K 30t/s/green"},
			{"Qwen3.8-27B 3/3/GEN 2.5K stalled/yellow", "Llama-3.2-1B 1/3/PP 40% 31K/77K/green"},
			{"gemma-4-31B 2/3/GEN 1.2K 30t/s/green", "Qwen3.8-27B 3/3/GEN 2.5K stalled/yellow"},
			{"Llama-3.2-1B 1/3/PP 40% 31K/77K/green", "gemma-4-31B 2/3/GEN 1.2K 30t/s/green"},
		}},
		{"four models page by two", []llm.Model{writing("m1", 1, 1), writing("m2", 2, 2), writing("m3", 3, 3), {Name: "m4", Loading: true}}, [][]string{
			{"m1 1/4/GEN 1 1t/s/green", "m2 2/4/GEN 2 2t/s/green"},
			{"m3 3/4/GEN 3 3t/s/green", "m4 4/4/load/yellow"},
			{"m1 1/4/GEN 1 1t/s/green", "m2 2/4/GEN 2 2t/s/green"},
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			status := llm.Status{Servers: []llm.Server{{Name: "oMLX", Live: true, Models: test.models}}}
			for i, want := range test.want {
				columns := llmBarColumns(status, turn(i))
				if got := columnTexts(columns); !slices.Equal(got, want) {
					t.Errorf("turn %d: %q, want %q", i, got, want)
				}
			}
		})
	}
	t.Run("every turn keeps the width of all", func(t *testing.T) {
		status := llm.Status{Servers: []llm.Server{{Name: "oMLX", Live: true, Models: []llm.Model{writing("gemma-4-31B-it", 1200, 30), stalled, prefilling}}}}
		for i := range 3 {
			for _, column := range llmBarColumns(status, turn(i)) {
				for _, wide := range []string{"Llama-3.2-1B 1/3", "gemma-4-31B 2/3", "Qwen3.8-27B 3/3", "PP 40% 31K/77K", "GEN 9.9K 999t/s"} {
					if !slices.Contains(column.Reserve, wide) {
						t.Errorf("turn %d, %s: reserve %q lacks %q", i, column.Label, column.Reserve, wide)
					}
				}
			}
		}
	})
}

func TestNewLLMGraph(t *testing.T) {
	t.Run("no server hides the block", func(t *testing.T) {
		graph := newLLMGraph(newHistory(), newHistory(), llm.Status{})
		if len(graph.Series) != 0 || len(graph.Footer) != 0 {
			t.Errorf("graph = %+v, want empty", graph)
		}
	})
	t.Run("busy server", func(t *testing.T) {
		generation := newHistory()
		generation.push(65)
		status := llm.Status{Servers: []llm.Server{{
			Name: "oMLX 0.8.4", Live: true, MemoryUsed: 20 * gibibyte, MemoryLimit: 32 * gibibyte,
			HasTotals: true, CacheEfficiency: 5.7, AvgPrefillSpeed: 6815.7, AvgGenerationSpeed: 65.5,
			PromptTokens: 2_891_739, CompletionTokens: 220_174, CachedTokens: 165_205,
			Models: []llm.Model{
				{Name: "Qwen3.8-27B-oQ4e-mtp-with-a-long-suffix", Size: 16 * gibibyte, Waiting: 2,
					Prefills:    []llm.Prefill{{Processed: 12_300, Total: 30_000, Speed: 6800, ETA: 2.6}},
					Generations: []llm.Generation{{Tokens: 412, Speed: 65}}},
				{Name: "bge-m3", Size: 1 * gibibyte, Idle: 10 * time.Minute},
			},
		}}}
		graph := newLLMGraph(generation, newHistory(), status)
		if graph.Title != "LLM" || headerTexts(graph) != "oMLX 0.8.4" ||
			!slices.Equal(seriesLabels(graph), []string{"Gen 65 t/s", "PP 0 t/s"}) {
			t.Errorf("title, header, labels = %q, %q, %q", graph.Title, headerTexts(graph), seriesLabels(graph))
		}
		var texts []string
		for _, line := range graph.Footer {
			texts = append(texts, lineText(line))
		}
		want := []string{
			"Qwen3.8-27B-oQ4e-mtp-with… · 16.0 GB · busy · 2 queued",
			"  PP · 12K/30K · 6.8K t/s · 3s",
			"  Gen · 412 tok · 65 t/s",
			"bge-m3 · 1.0 GB · idle 10m",
			"Models 20.0/32.0 GB",
			"Cache 5.7% · Ø PP 6.8K t/s · Ø Gen 66 t/s",
			"In 2.9M · Out 220K · Cached 165K tok",
		}
		if !slices.Equal(texts, want) {
			t.Errorf("footer =\n%s\nwant\n%s", strings.Join(texts, "\n"), strings.Join(want, "\n"))
		}
		// Only the label is green, like on every request line.
		for _, line := range graph.Footer[1:3] {
			if line.Parts[0].Tone != "green" || line.Parts[1].Tone != "" {
				t.Errorf("request line %q: tones %q, %q; want green label, grey rest", lineText(line), line.Parts[0].Tone, line.Parts[1].Tone)
			}
		}
		if prefill := graph.Footer[1]; prefill.FillLabel != "41%" || prefill.Fill != 0.41 {
			t.Errorf("prefill bar = %v (%q), want 0.41 (41%%)", prefill.Fill, prefill.FillLabel)
		}
	})
	// Without live data the speeds are always 0, so the plot would stay empty.
	t.Run("server without live data has no speed graph", func(t *testing.T) {
		status := llm.Status{Servers: []llm.Server{{Name: "Ollama", MemoryUsed: 2 * gibibyte,
			Models: []llm.Model{{Name: "llama3.2:1b", Size: 2 * gibibyte, ExpiresIn: 29 * time.Minute}}}}}
		graph := newLLMGraph(newHistory(), newHistory(), status)
		var texts []string
		for _, line := range graph.Footer {
			texts = append(texts, lineText(line))
		}
		want := []string{"llama3.2:1b · 2.0 GB · unload in 29m", "Models 2.0 GB"}
		if len(graph.Series) != 0 || !slices.Equal(texts, want) || headerTexts(graph) != "Ollama" {
			t.Errorf("series = %d, footer = %q, header = %q; want 0, %q, [Ollama]", len(graph.Series), texts, headerTexts(graph), want)
		}
	})
	t.Run("prefill with unknown size has no bar", func(t *testing.T) {
		status := llm.Status{Servers: []llm.Server{{Name: "Ollama", Live: true,
			Models: []llm.Model{{Name: "llama3.2:1b", Prefills: []llm.Prefill{{Processed: 1556, Speed: 812}}}}}}}
		graph := newLLMGraph(newHistory(), newHistory(), status)
		if texts := llmFooterTexts(graph); len(texts) < 2 || texts[1] != "  PP · 1.6K tok · 812 t/s" || graph.Footer[1].Fill != 0 {
			t.Errorf("footer = %q, fill = %v; want line 2 \"  PP · 1.6K tok · 812 t/s\" without bar", texts, graph.Footer[1].Fill)
		}
	})
	// Ollama's speeds need two readings of a request; until then they are 0,
	// which is never true while a model works, so the speed is left out.
	t.Run("unknown speed is left out", func(t *testing.T) {
		status := llm.Status{Servers: []llm.Server{{Name: "Ollama", Live: true, Models: []llm.Model{{Name: "llama3.2:1b",
			Prefills:    []llm.Prefill{{Processed: 10_240}},
			Generations: []llm.Generation{{Tokens: 10}},
		}}}}}
		graph := newLLMGraph(newHistory(), newHistory(), status)
		want := []string{"llama3.2:1b · busy", "  PP · 10K tok", "  Gen · 10 tok"}
		if texts := llmFooterTexts(graph); len(texts) < 3 || !slices.Equal(texts[:3], want) {
			t.Errorf("footer = %q, want it to start with %q", texts, want)
		}
	})
	// Claude Code sessions have no size and no token count while a request runs.
	t.Run("claude code sessions", func(t *testing.T) {
		status := llm.Status{Servers: []llm.Server{{Name: "Claude Code", Live: true, Models: []llm.Model{
			{Name: "app · opus-5-5", Context: 142_004, Generations: []llm.Generation{{Elapsed: 42 * time.Second}}},
			{Name: "web · sonnet-5-5", Idle: 3 * time.Minute, LastSpeed: 142, Sessions: 2, Context: 8_400},
			// The project is cut, not the model.
			{Name: "developer-framework · opus-5-5", Idle: 30 * time.Second, LastSpeed: 60, Sessions: 1},
		}}}}
		graph := newLLMGraph(newHistory(), newHistory(), status)
		want := []string{"app · opus-5-5 · ctx 142K · busy", "  Gen · 42s", "web · sonnet-5-5 · ctx 8.4K · 142 t/s · 2 sessions · idle 3m",
			"developer-fram… · opus-5-5 · 60 t/s · idle <1m"}
		if texts := llmFooterTexts(graph); !slices.Equal(texts, want) || headerTexts(graph) != "Claude Code" {
			t.Errorf("footer = %q, header = %q; want %q, Claude Code", texts, headerTexts(graph), want)
		}
	})
	// Kiro logs credits but no tokens, so a busy session has no speed.
	t.Run("kiro sessions", func(t *testing.T) {
		status := llm.Status{Servers: []llm.Server{{Name: "Kiro", Live: true, Models: []llm.Model{
			{Name: "app · sonnet-4.5", Sessions: 1, Credits: 0.5, Generations: []llm.Generation{{}}},
			{Name: "web · opus-4.8", Sessions: 2, Credits: 1.25, Idle: 2 * time.Minute},
		}}}}
		graph := newLLMGraph(newHistory(), newHistory(), status)
		want := []string{"app · sonnet-4.5 · 0.50 credits · busy", "  Gen", "web · opus-4.8 · 2 sessions · 1.25 credits · idle 2m"}
		if texts := llmFooterTexts(graph); !slices.Equal(texts, want) {
			t.Errorf("footer = %q, want %q", texts, want)
		}
	})
	t.Run("stalled request", func(t *testing.T) {
		status := llm.Status{Servers: []llm.Server{{Name: "oMLX", Live: true, Models: []llm.Model{{Name: "qwen",
			Generations: []llm.Generation{{Tokens: 2509, SinceLastToken: time.Minute}}}}}}}
		graph := newLLMGraph(newHistory(), newHistory(), status)
		line := graph.Footer[1]
		if lineText(line) != "  Gen · 2.5K tok · stalled 1m" || line.Parts[0].Tone != "green" || line.Parts[2].Tone != "yellow" {
			t.Errorf("line = %q, tones %+v; want \"  Gen · 2.5K tok · stalled 1m\" with a green label and yellow stall", lineText(line), line.Parts)
		}
	})
	t.Run("no model loaded", func(t *testing.T) {
		graph := newLLMGraph(newHistory(), newHistory(), llm.Status{Servers: []llm.Server{{Name: "Ollama"}}})
		if texts := llmFooterTexts(graph); !slices.Equal(texts, []string{"No model loaded"}) {
			t.Errorf("footer = %q, want [No model loaded]", texts)
		}
	})
	// With several servers each model is listed under its server.
	t.Run("models grouped by server", func(t *testing.T) {
		status := llm.Status{Servers: []llm.Server{
			{Name: "oMLX 0.8.4", Live: true, MemoryUsed: 16 * gibibyte, Models: []llm.Model{{Name: "qwen", Size: 16 * gibibyte}}},
			{Name: "Ollama"},
		}}
		graph := newLLMGraph(newHistory(), newHistory(), status)
		want := []string{"oMLX 0.8.4 · 16.0 GB", "qwen · 16.0 GB", "Ollama", "No model loaded"}
		if texts := llmFooterTexts(graph); !slices.Equal(texts, want) || headerTexts(graph) != "oMLX 0.8.4 · Ollama" {
			t.Errorf("footer = %q, header = %q; want %q, [oMLX 0.8.4 Ollama]", texts, headerTexts(graph), want)
		}
	})
	// Hidden series are stored under the title, so it must not change with the servers.
	t.Run("title stays the same for any server", func(t *testing.T) {
		status := llm.Status{Servers: []llm.Server{{Name: "oMLX 0.9.0", Live: true}, {Name: "Ollama"}}}
		if graph := newLLMGraph(newHistory(), newHistory(), status); graph.Title != "LLM" {
			t.Errorf("title = %q, want LLM", graph.Title)
		}
	})
}

func TestBarModelName(t *testing.T) {
	tests := map[string]string{
		"Qwen3.8-27B-oQ4e-mtp":                     "Qwen3.8-27B",
		"gemma-4-31B-it-qat-uncensored-heretic":    "gemma-4-31B",
		"mlx-community/Llama-3.2-1B-Instruct-4bit": "Llama-3.2-1B",
		"qwen3:30b-a3b-q4_K_M":                     "qwen3:30b",
		"llama3.1:latest":                          "llama3.1",
		"bge-m3-mlx-fp16":                          "bge-m3-mlx-fp16",
		"some-really-long-model-name-without-size": "some-really-lon…",
	}
	for name, want := range tests {
		if got := barModelName(name); got != want {
			t.Errorf("barModelName(%q) = %q, want %q", name, got, want)
		}
	}
}
