package menubar

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/toniarndt/llm-status/internal/llm"
)

// minTokenPeak keeps a few tokens per second from filling the LLM graph.
const minTokenPeak = 20

// maxModelNameLength keeps model lines short enough to stay legible in the menu.
const maxModelNameLength = 26

// maxRequestLines limits the request lines per model, so a busy batch does not
// make the menu taller than the screen.
const maxRequestLines = 4

// maxBarModelNameLength keeps the model name in the menu bar about as wide as
// the network column.
const maxBarModelNameLength = 16

// maxBarModels limits the LLM columns: macOS hides a menu bar item that does
// not fit, so a busy server must not make it much wider.
const maxBarModels = 2

// rotateEvery is how long the LLM columns show the same models when more work
// than fit.
const rotateEvery = 4 * time.Second

// llmBarColumns is one menu bar column per working or loading model, up to
// maxBarModels: its name on top and what it does below (see modelActivity), or
// "load" in yellow, ordered by what matters most (see activityRank). When more
// models work, the columns page through all of them every rotateEvery, each
// label with its place ("Qwen3.8-27B 3/4"). With nothing in progress there is
// one column: "LLM/–" without a loaded model, "LLM/on" when no server reports
// live data (a loaded model may be busy) and "LLM/idle" otherwise. Without a
// running server it is "LLM/off", so the menu bar item stays visible.
// shortcut: with one server with and one without live data, "idle" only covers
// the one with live data.
func llmBarColumns(status llm.Status, now time.Time) []llmColumn {
	if len(status.Servers) == 0 {
		return []llmColumn{{Label: "LLM", Value: "off", Reserve: []string{"idle"}}}
	}
	var active []llm.Model
	for _, model := range status.Models() {
		if model.Busy() || model.Loading {
			active = append(active, model)
		}
	}
	if len(active) == 0 {
		switch {
		case len(status.Models()) == 0:
			return []llmColumn{{Label: "LLM", Value: "–", Reserve: []string{"idle"}}}
		case !status.Live():
			return []llmColumn{{Label: "LLM", Value: "on", Reserve: []string{"idle"}}}
		default:
			return []llmColumn{{Label: "LLM", Value: "idle", Reserve: []string{"idle"}}}
		}
	}
	// Stable, so models of the same rank keep their place from one update to the next.
	slices.SortStableFunc(active, func(a, b llm.Model) int { return activityRank(b) - activityRank(a) })
	columns := make([]llmColumn, len(active))
	for i, model := range active {
		columns[i] = modelColumn(model)
	}
	if len(columns) <= maxBarModels {
		return columns
	}
	// Both columns keep the width of every model, so a new page does not move
	// the rest of the menu bar.
	var reserve []string
	for i := range columns {
		columns[i].Label += fmt.Sprintf(" %d/%d", i+1, len(columns))
		reserve = append(reserve, columns[i].Label, columns[i].Value)
		reserve = append(reserve, columns[i].Reserve...)
	}
	page := int(now.Unix() / int64(rotateEvery/time.Second))
	shown := make([]llmColumn, maxBarModels)
	for slot := range shown {
		shown[slot] = columns[(page*maxBarModels+slot)%len(columns)]
		shown[slot].Reserve = reserve
	}
	return shown
}

// modelColumn is the menu bar column of one working or loading model.
func modelColumn(model llm.Model) llmColumn {
	column := llmColumn{Label: barModelName(model.Name)}
	// A Claude Code session (the only kind with sessions) names its model only
	// with its first answer; until then its name is just the project.
	if model.Sessions > 0 && !strings.Contains(model.Name, " · ") {
		column.Label = "LLM"
	}
	if !model.Busy() {
		column.Value, column.Tone, column.Reserve = "load", "yellow", []string{"load"}
		return column
	}
	column.Value, column.Tone = modelActivity(model)
	column.Reserve = []string{activityReserve(model)}
	return column
}

// activityRank orders the LLM columns: a model reading a prompt first, as that
// keeps a reply from starting, then one writing, then one loading, then one
// whose requests all stalled.
func activityRank(model llm.Model) int {
	if len(model.Prefills) > 0 {
		return 3
	}
	for _, generation := range model.Generations {
		if !generation.Stalled() {
			return 2
		}
	}
	if !model.Busy() && model.Loading {
		return 1
	}
	return 0
}

// modelActivity is the bottom line of the menu bar column and its tone:
// "PP 41% 31K/77K" while the model reads a prompt ("PP 1.6K" tokens done when
// the size is unknown, as with Ollama), "GEN 2.5K 65t/s" with the tokens written
// so far while it writes ("GEN 2.5K" before the first speed reading; Claude Code
// knows neither tokens nor speed yet, only the request's time so far: "GEN 42s",
// or "GEN –" without one), and
// "GEN 2.5K stalled" in yellow when the request has stopped producing tokens.
func modelActivity(model llm.Model) (string, string) {
	if len(model.Prefills) > 0 {
		processed, total := 0, 0
		for _, prefill := range model.Prefills {
			processed += prefill.Processed
			total += prefill.Total
		}
		if total == 0 {
			return "PP " + formatCount(float64(processed)), "green"
		}
		percent := formatPercent(min(float64(processed)/float64(total), 1) * 100)
		return fmt.Sprintf("PP %s %s/%s", percent, formatCount(float64(processed)), formatCount(float64(total))), "green"
	}
	generation := shownGeneration(model.Generations)
	// Claude Code logs the tokens only when the answer is done.
	text := "GEN"
	if generation.Tokens > 0 {
		text += " " + formatCount(float64(generation.Tokens))
	}
	switch {
	case generation.Stalled():
		return text + " stalled", "yellow"
	case generation.Speed > 0:
		return text + " " + formatCount(generation.Speed) + "t/s", "green"
	case generation.Tokens > 0:
		// 0 means not measured yet (see requestLine).
		return text, "green"
	case generation.Elapsed > 0:
		return text + " " + formatStall(generation.Elapsed), "green"
	default:
		return text + " –", "green"
	}
}

// activityReserve is the widest value modelActivity can show for the model:
// without a token count (Claude Code, at most "GEN 59s") "GEN 999t/s", otherwise
// "GEN 9.9K 999t/s".
// A prompt's progress or a stall may still widen the column.
func activityReserve(model llm.Model) string {
	if len(model.Prefills) == 0 && shownGeneration(model.Generations).Tokens == 0 {
		return "GEN 999t/s"
	}
	return "GEN 9.9K 999t/s"
}

// shownGeneration picks the request the menu bar follows: a working one before
// a stalled one, then the fastest.
func shownGeneration(generations []llm.Generation) llm.Generation {
	shown := generations[0]
	for _, generation := range generations[1:] {
		if shown.Stalled() && !generation.Stalled() ||
			shown.Stalled() == generation.Stalled() && generation.Speed > shown.Speed {
			shown = generation
		}
	}
	return shown
}

// parameterCount matches a model size like "27B", "0.6b" or "350M".
var parameterCount = regexp.MustCompile(`^\d+(\.\d+)?[bBmM]$`)

// barModelName shortens a model name for the menu bar: just the model of a
// Claude Code session ("mac-status · opus-5-5" → "opus-5-5"), no organization
// ("mlx-community/"), no ":latest", and nothing after the parameter count, which
// is usually quantization and format ("Qwen3.8-27B-oQ4e-mtp" → "Qwen3.8-27B",
// "qwen3:30b-a3b-q4_K_M" → "qwen3:30b"). Names without one are cut with "…".
func barModelName(name string) string {
	if _, model, ok := strings.Cut(name, " · "); ok {
		name = model
	}
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	name = strings.TrimSuffix(name, ":latest")
	segments := strings.Split(name, "-")
	for i, segment := range segments {
		// Ollama puts the size in the tag: "qwen3:30b".
		_, tag, _ := strings.Cut(segment, ":")
		if i > 0 && parameterCount.MatchString(segment) || parameterCount.MatchString(tag) {
			name = strings.Join(segments[:i+1], "-")
			break
		}
	}
	runes := []rune(name)
	if len(runes) <= maxBarModelNameLength {
		return name
	}
	return string(runes[:maxBarModelNameLength-1]) + "…"
}

// tokenSeries labels a token rate like "Gen 65 t/s".
func tokenSeries(name string, values history) graphSeries {
	peak := float64(minTokenPeak)
	for _, value := range values.values {
		peak = max(peak, value)
	}
	return graphSeries{
		Name:      name,
		Label:     name + " " + formatCount(values.latest()) + " t/s",
		Values:    values.values,
		Peak:      peak,
		PeakLabel: formatCount(peak) + " t/s",
	}
}

// newLLMGraph shows the running servers next to the title, generation and
// prefill speed over time (only for servers with live data), then per server
// one line per loaded model with its live requests below it, the model memory
// and the session totals. With several servers each one starts with its name
// and memory. Without a running server the block is empty and hidden.
func newLLMGraph(generation, prefill history, status llm.Status) menuGraph {
	// A fixed title: hidden series are stored under it.
	graph := menuGraph{Title: "LLM"}
	if len(status.Servers) == 0 {
		return graph
	}
	if status.Live() {
		graph.Series = []graphSeries{tokenSeries("Gen", generation), tokenSeries("PP", prefill)}
	}
	several := len(status.Servers) > 1
	for _, server := range status.Servers {
		graph.Header = append(graph.Header, footerPart{Text: server.Name})
		if several {
			graph.Footer = append(graph.Footer, modelMemoryLine(server, true))
		}
		for _, model := range server.Models {
			graph.Footer = append(graph.Footer, modelLines(model)...)
		}
		if len(server.Models) == 0 {
			graph.Footer = append(graph.Footer, plainLine("No model loaded"))
		}
		if !several && server.MemoryUsed > 0 {
			graph.Footer = append(graph.Footer, modelMemoryLine(server, false))
		}
		if server.HasTotals {
			graph.Footer = append(graph.Footer, totalsLines(server)...)
		}
	}
	return graph
}

// modelLines: "Qwen3.8-27B-oQ4e · 16.4 GB · idle 10m" ("app · opus-5-5 ·
// ctx 142K · idle 3m" with a Claude Code session's context size), then one line
// per request: prefill with a progress bar, or generation with its speed.
func modelLines(model llm.Model) []footerLine {
	head := plainLine(shortName(model.Name))
	// A cloud model (Claude Code) takes no memory on this Mac.
	if model.Size > 0 {
		head.Parts = append(head.Parts, footerPart{Text: formatGB(model.Size)})
	}
	if model.Context > 0 {
		head.Parts = append(head.Parts, footerPart{Text: "ctx " + formatCount(float64(model.Context))})
	}
	if model.LastSpeed > 0 && !model.Busy() {
		head.Parts = append(head.Parts, footerPart{Text: formatCount(model.LastSpeed) + " t/s"})
	}
	if model.Sessions > 1 {
		head.Parts = append(head.Parts, footerPart{Text: fmt.Sprintf("%d sessions", model.Sessions)})
	}
	if model.Credits > 0 {
		head.Parts = append(head.Parts, footerPart{Text: fmt.Sprintf("%.2f credits", model.Credits)})
	}
	switch {
	case model.Loading:
		head.Parts = append(head.Parts, footerPart{Text: "loading", Tone: "yellow"})
	case model.Busy():
		head.Parts = append(head.Parts, footerPart{Text: "busy", Tone: "green"})
	case model.Idle >= time.Minute:
		head.Parts = append(head.Parts, footerPart{Text: "idle " + formatUptime(model.Idle)})
	case model.Idle > 0:
		head.Parts = append(head.Parts, footerPart{Text: "idle <1m"})
	}
	if model.Waiting > 0 {
		head.Parts = append(head.Parts, footerPart{Text: fmt.Sprintf("%d queued", model.Waiting), Tone: "orange"})
	}
	if model.ExpiresIn > 0 && !model.Busy() {
		head.Parts = append(head.Parts, footerPart{Text: "unload in " + formatUptime(max(model.ExpiresIn, time.Minute))})
	}
	lines := []footerLine{head}
	requests := 0
	for _, prefill := range model.Prefills {
		if requests == maxRequestLines {
			break
		}
		lines = append(lines, prefillLine(prefill))
		requests++
	}
	for _, generation := range model.Generations {
		if requests == maxRequestLines {
			break
		}
		lines = append(lines, generationLine(generation))
		requests++
	}
	if hidden := len(model.Prefills) + len(model.Generations) - requests; hidden > 0 {
		lines = append(lines, plainLine(fmt.Sprintf("  + %d more", hidden)))
	}
	return lines
}

// prefillLine: "  PP · 12K/30K · 6.8K t/s · 3s" with a progress bar and "41%".
// Without a known prompt size (Ollama) it is "  PP · 1.6K tok · 812 t/s", without bar.
func prefillLine(prefill llm.Prefill) footerLine {
	if prefill.Total == 0 {
		return requestLine("  PP", formatCount(float64(prefill.Processed))+" tok", prefill.Speed)
	}
	line := requestLine("  PP", formatCount(float64(prefill.Processed))+"/"+formatCount(float64(prefill.Total)), prefill.Speed)
	if prefill.ETA > 0 {
		line.Parts = append(line.Parts, footerPart{Text: formatSeconds(prefill.ETA)})
	}
	// A zero fill hides the bar, so a just-started prefill shows an empty sliver.
	line.Fill = max(prefill.Progress(), 0.001)
	line.FillLabel = formatPercent(prefill.Progress() * 100)
	return line
}

// generationLine: "  Gen · 412 tok · 65 t/s", or "  Gen · 42s" with just the
// request's time so far (Claude Code). A stalled request says so in yellow
// instead of its speed: "  Gen · 2.5K tok · stalled 1m".
func generationLine(generation llm.Generation) footerLine {
	amount := ""
	if generation.Tokens > 0 {
		amount = formatCount(float64(generation.Tokens)) + " tok"
	}
	if generation.Stalled() {
		line := requestLine("  Gen", amount, 0)
		line.Parts = append(line.Parts, footerPart{Text: "stalled " + formatStall(generation.SinceLastToken), Tone: "yellow"})
		return line
	}
	line := requestLine("  Gen", amount, generation.Speed)
	if generation.Elapsed > 0 {
		line.Parts = append(line.Parts, footerPart{Text: formatStall(generation.Elapsed)})
	}
	return line
}

// formatStall: "45s", "3m"; also the time a request has taken so far.
func formatStall(pause time.Duration) string {
	if pause < time.Minute {
		return formatSeconds(pause.Seconds())
	}
	return formatUptime(pause)
}

// requestLine is a request line: the label in green, then the amount (left out
// when empty) and the speed. A speed of 0 is never true while a model works but
// means not measured yet (Ollama and Claude Code need two readings), so it is
// left out too.
func requestLine(label, amount string, speed float64) footerLine {
	line := footerLine{Parts: []footerPart{{Text: label, Tone: "green"}}}
	if amount != "" {
		line.Parts = append(line.Parts, footerPart{Text: amount})
	}
	if speed > 0 {
		line.Parts = append(line.Parts, footerPart{Text: formatCount(speed) + " t/s"})
	}
	return line
}

// modelMemoryLine shows the model memory of a server: "Models 19.6/31.0 GB"
// with a fill bar when the server has a limit, "Models 1.4 GB" otherwise. A named
// line starts with the server instead ("Ollama · 1.4 GB", just "Ollama" while
// no model is loaded).
func modelMemoryLine(server llm.Server, named bool) footerLine {
	if named && server.MemoryUsed == 0 {
		return plainLine(server.Name)
	}
	amount := formatGB(server.MemoryUsed)
	if server.MemoryLimit > 0 {
		amount = formatAmount(server.MemoryUsed, server.MemoryLimit, gibibyte)
	}
	line := plainLine("Models " + amount)
	if named {
		line = plainLine(server.Name, amount)
	}
	// Over the soft limit the server evicts caches, over the hard one requests stall.
	switch server.MemoryPressure {
	case "soft":
		line.Parts = append(line.Parts, footerPart{Text: "pressure: soft", Tone: "orange"})
	case "hard":
		line.Parts = append(line.Parts, footerPart{Text: "pressure: hard", Tone: "red"})
	}
	if server.MemoryLimit > 0 {
		line.Fill = float64(server.MemoryUsed) / float64(server.MemoryLimit)
		line.FillLabel = formatPercent(min(line.Fill, 1) * 100)
	}
	return line
}

// totalsLines: "Cache 5.7% · Ø PP 6.8K t/s · Ø Gen 66 t/s" and
// "In 2.9M · Out 220K · Cached 165K tok" for the server session.
func totalsLines(server llm.Server) []footerLine {
	return []footerLine{
		plainLine(
			fmt.Sprintf("Cache %.1f%%", server.CacheEfficiency),
			"Ø PP "+formatCount(server.AvgPrefillSpeed)+" t/s",
			"Ø Gen "+formatCount(server.AvgGenerationSpeed)+" t/s",
		),
		plainLine(
			"In "+formatCount(float64(server.PromptTokens)),
			"Out "+formatCount(float64(server.CompletionTokens)),
			"Cached "+formatCount(float64(server.CachedTokens))+" tok",
		),
	}
}

// shortName cuts long model names with an ellipsis. In "project · model"
// (Claude Code) the project is cut, so the model stays readable.
func shortName(name string) string {
	runes := []rune(name)
	if len(runes) <= maxModelNameLength {
		return name
	}
	if project, model, ok := strings.Cut(name, " · "); ok {
		if keep := maxModelNameLength - len([]rune(model)) - len([]rune(" · ")) - 1; keep > 0 {
			return string([]rune(project)[:keep]) + "… · " + model
		}
	}
	return string(runes[:maxModelNameLength-1]) + "…"
}
