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
		{"claude code session without a token count", server(llm.Model{Name: "cc-test · haiku-5-5", Generations: []llm.Generation{{Elapsed: 42 * time.Second}}}), []string{"GEN 59s"}},
		{"loading", server(llm.Model{Name: "llama3.2:1b", Loading: true}), []string{"load"}},
		{"idle", server(llm.Model{Name: "llama3.2:1b"}), []string{"idle"}},
		{"claude code answer just finished", server(llm.Model{Name: "cc-test · haiku-5-5", Sessions: 1, Idle: 3 * time.Second,
			Finished: llm.Generation{Elapsed: 14 * time.Second, Speed: 92}}), []string{"GEN 59s 999t/s"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := llmBarColumns(test.status, &barPager{}, time.Unix(0, 0))[0].Reserve; !slices.Equal(got, test.want) {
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
		// oMLX lists no activity while it reads a short prompt, only a request.
		{"request no model reports", llm.Status{Servers: []llm.Server{{Name: "oMLX", Live: true, Requests: 1, Models: []llm.Model{{Name: "a"}}}}},
			[]string{"LLM/busy/green"}},
		{"request no model reports next to a working model", llm.Status{Servers: []llm.Server{{Name: "oMLX", Live: true, Requests: 2,
			Models: []llm.Model{writing("a", 10, 5), {Name: "b"}}}}}, []string{"a/GEN 10 5t/s/green"}},
		// oMLX knows how long a request runs, so it is ordered like a coding agent's turn.
		{"local request running longer than a session", server(
			llm.Model{Name: "app · opus-5-5", Sessions: 1, Generations: []llm.Generation{{Elapsed: 42 * time.Second}}},
			llm.Model{Name: "qwen", Generations: []llm.Generation{{Tokens: 900, Speed: 30, Elapsed: 2 * time.Minute}}},
		), []string{"qwen/GEN 900 30t/s/green", "app/GEN 42s/green"}},
		{"loading", server(llm.Model{Name: "Qwen3.8-27B-oQ4e-mtp", Loading: true}), []string{"Qwen3.8-27B/load/yellow"}},
		{"tokens and speed of the fastest request", server(llm.Model{Name: "Qwen3.8-27B-oQ4e-mtp", Generations: []llm.Generation{
			{Tokens: 80, Speed: 20}, {Tokens: 2509, Speed: 65.4},
		}}), []string{"Qwen3.8-27B/GEN 2.5K 65t/s/green"}},
		// The first reading of an Ollama request has no speed yet.
		{"speed not measured yet", server(writing("a", 10, 0)), []string{"a/GEN 10/green"}},
		// Claude Code: the session's project names the column, so sessions of one
		// model tell apart; while it writes only the request's time so far is known.
		{"claude code session", server(llm.Model{Name: "mac-status · opus-5-5", Sessions: 1, Generations: []llm.Generation{{Elapsed: 42 * time.Second}}}),
			[]string{"mac-status/GEN 42s/green"}},
		{"claude code session, long request", server(llm.Model{Name: "mac-status · opus-5-5", Sessions: 1, Generations: []llm.Generation{{Elapsed: 3*time.Minute + 20*time.Second}}}),
			[]string{"mac-status/GEN 3m/green"}},
		// "…" would look cut off; a dash says there is no value yet, like "LLM/–".
		// Before its first answer a session's name is just its project.
		{"claude code session, nothing known yet", server(llm.Model{Name: "cc-test", Sessions: 1, Generations: []llm.Generation{{}}}), []string{"cc-test/GEN –/green"}},
		{"long project name", server(llm.Model{Name: "developer-framework · opus-5-5", Sessions: 1, Generations: []llm.Generation{{Elapsed: time.Second}}}),
			[]string{"developer-f…/GEN 1s/green"}},
		// Ollama does not know the prompt size while it reads it: show the tokens done.
		{"prefill size unknown", server(llm.Model{Name: "llama3:8b", Prefills: []llm.Prefill{{Processed: 1556}}}), []string{"llama3:8b/PP 1.6K/green"}},
		{"stalled", server(stalled), []string{"Qwen3.8-27B/GEN 2.5K stalled/yellow"}},
		// A coding agent's answer just ended: its duration and speed, plain as it is done.
		{"claude code answer just finished", server(llm.Model{Name: "mac-status · opus-5-5", Sessions: 1, Idle: 3 * time.Second,
			Finished: llm.Generation{Elapsed: 14 * time.Second, Speed: 92}}), []string{"mac-status/GEN 14s 92t/s/"}},
		{"finished answer too short for a speed", server(llm.Model{Name: "mac-status · opus-5-5", Sessions: 1, Idle: 3 * time.Second,
			Finished: llm.Generation{Elapsed: 2 * time.Second}}), []string{"mac-status/GEN 2s/"}},
		// The session that started first comes first, so new ones join at the end.
		{"sessions of one model in several projects", server(
			llm.Model{Name: "app · opus-5-5", Sessions: 1, Generations: []llm.Generation{{Elapsed: 42 * time.Second}}},
			llm.Model{Name: "mac-status · opus-5-5", Sessions: 1, Generations: []llm.Generation{{Elapsed: 3*time.Minute + 20*time.Second}}},
		), []string{"mac-status/GEN 3m/green", "app/GEN 42s/green"}},
		{"sessions before their first answer", server(
			llm.Model{Name: "app", Sessions: 1, Generations: []llm.Generation{{Elapsed: 2 * time.Second}}},
			llm.Model{Name: "git-runner", Sessions: 1, Generations: []llm.Generation{{Elapsed: 5 * time.Second}}},
		), []string{"git-runner/GEN 5s/green", "app/GEN 2s/green"}},
		{"finished answer after finishedHold", server(llm.Model{Name: "mac-status · opus-5-5", Sessions: 1, Idle: finishedHold,
			Finished: llm.Generation{Elapsed: 14 * time.Second, Speed: 92}}), []string{"LLM/idle/"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := columnTexts(llmBarColumns(test.status, &barPager{}, time.Unix(0, 0))); !slices.Equal(got, test.want) {
				t.Errorf("llmBarColumns() = %q, want %q", got, test.want)
			}
		})
	}
}

// Two working models get a column each, most important first. With more, both
// columns page together every rotateEvery, two models a page, with the page in
// a small column at the right ("2/3"), and keep the width of all, so the menu
// bar item stays narrow enough not to be hidden by macOS and does not jump. A
// last page with one model shows it at the right, next to the page, and keeps
// an empty first column.
func TestLLMBarColumnsRotate(t *testing.T) {
	writing := func(name string, tokens int, speed float64) llm.Model {
		return llm.Model{Name: name, Generations: []llm.Generation{{Tokens: tokens, Speed: speed}}}
	}
	prefilling := llm.Model{Name: "mlx-community/Llama-3.2-1B-4bit", Prefills: []llm.Prefill{{Processed: 31_000, Total: 77_000}}}
	stalled := llm.Model{Name: "Qwen3.8-27B-oQ4e-mtp", Generations: []llm.Generation{{Tokens: 2509, SinceLastToken: time.Minute}}}
	finished := llm.Model{Name: "app · opus-5-5", Sessions: 1, Idle: time.Second, Finished: llm.Generation{Elapsed: 14 * time.Second, Speed: 92}}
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
		{"three models page by two", []llm.Model{writing("gemma-4-31B-it", 1200, 30), stalled, prefilling}, [][]string{
			{"Llama-3.2-1B/PP 40% 31K/77K/green", "gemma-4-31B/GEN 1.2K 30t/s/green", "1/2//"},
			{"//", "Qwen3.8-27B/GEN 2.5K stalled/yellow", "2/2//"},
			{"Llama-3.2-1B/PP 40% 31K/77K/green", "gemma-4-31B/GEN 1.2K 30t/s/green", "1/2//"},
		}},
		{"working model before a finished one", []llm.Model{finished, writing("gemma-4-31B-it", 1200, 30)}, [][]string{
			{"gemma-4-31B/GEN 1.2K 30t/s/green", "app/GEN 14s 92t/s/"},
		}},
		{"stalled model before a finished one", []llm.Model{finished, stalled}, [][]string{
			{"Qwen3.8-27B/GEN 2.5K stalled/yellow", "app/GEN 14s 92t/s/"},
		}},
		// A finished answer only fills a free column; it never makes the columns page.
		{"finished model left out instead of paging", []llm.Model{finished, writing("m1", 1, 1), writing("m2", 2, 2)}, [][]string{
			{"m1/GEN 1 1t/s/green", "m2/GEN 2 2t/s/green"},
		}},
		// Finished answers fill the free columns, the newest first.
		{"newest finished answer fills the free column", []llm.Model{
			{Name: "a · sonnet-5-5", Sessions: 1, Idle: 5 * time.Second, Finished: llm.Generation{Elapsed: 30 * time.Second, Speed: 95}},
			writing("m1", 1, 1),
			{Name: "b · opus-5-5", Sessions: 1, Idle: time.Second, Finished: llm.Generation{Elapsed: 41 * time.Second, Speed: 100}},
		}, [][]string{
			{"m1/GEN 1 1t/s/green", "b/GEN 41s 100t/s/"},
		}},
		{"four models page by two", []llm.Model{writing("m1", 1, 1), writing("m2", 2, 2), writing("m3", 3, 3), {Name: "m4", Loading: true}}, [][]string{
			{"m1/GEN 1 1t/s/green", "m2/GEN 2 2t/s/green", "1/2//"},
			{"m3/GEN 3 3t/s/green", "m4/load/yellow", "2/2//"},
			{"m1/GEN 1 1t/s/green", "m2/GEN 2 2t/s/green", "1/2//"},
		}},
		{"five models on three pages", []llm.Model{writing("m1", 1, 1), writing("m2", 2, 2), writing("m3", 3, 3), writing("m4", 4, 4), writing("m5", 5, 5)}, [][]string{
			{"m1/GEN 1 1t/s/green", "m2/GEN 2 2t/s/green", "1/3//"},
			{"m3/GEN 3 3t/s/green", "m4/GEN 4 4t/s/green", "2/3//"},
			{"//", "m5/GEN 5 5t/s/green", "3/3//"},
			{"m1/GEN 1 1t/s/green", "m2/GEN 2 2t/s/green", "1/3//"},
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			status := llm.Status{Servers: []llm.Server{{Name: "oMLX", Live: true, Models: test.models}}}
			var pager barPager
			for i, want := range test.want {
				columns := llmBarColumns(status, &pager, turn(i))
				if got := columnTexts(columns); !slices.Equal(got, want) {
					t.Errorf("turn %d: %q, want %q", i, got, want)
				}
			}
		})
	}
	t.Run("every page keeps the width of all", func(t *testing.T) {
		status := llm.Status{Servers: []llm.Server{{Name: "oMLX", Live: true, Models: []llm.Model{writing("gemma-4-31B-it", 1200, 30), stalled, prefilling}}}}
		var pager barPager
		for i := range 2 {
			for _, column := range llmBarColumns(status, &pager, turn(i))[:maxBarModels] {
				for _, wide := range []string{"Llama-3.2-1B", "gemma-4-31B", "Qwen3.8-27B", "PP 40% 31K/77K", "GEN 9.9K 999t/s"} {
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
	// A local model shows how full its context is while a request runs.
	t.Run("context with its limit", func(t *testing.T) {
		status := llm.Status{Servers: []llm.Server{{Name: "oMLX", Live: true, Models: []llm.Model{{Name: "qwen",
			Context: 9412, ContextLimit: 32768, Generations: []llm.Generation{{Tokens: 412, Speed: 65, Elapsed: 12 * time.Second}}}}}}}
		graph := newLLMGraph(newHistory(), newHistory(), status)
		want := []string{"qwen · ctx 9.4K/33K · busy", "  Gen · 412 tok · 65 t/s · 12s"}
		if texts := llmFooterTexts(graph); len(texts) < 2 || !slices.Equal(texts[:2], want) {
			t.Errorf("footer = %q, want it to start with %q", texts, want)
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
