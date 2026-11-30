package menubar

// menuGraph is one graph block in the menu, sent to AppKit as JSON. Series
// colors follow their order (blue, orange, green).
type menuGraph struct {
	Title     string        `json:"title"`
	Series    []graphSeries `json:"series,omitempty"`
	Bars      []float64     `json:"bars,omitempty"`      // 0–100 each, drawn below the plot
	BarsLabel string        `json:"barsLabel,omitempty"` // drawn left of the bars
	Header    []footerPart  `json:"header,omitempty"`    // right side of the header row, for blocks without series
	Footer    []footerLine  `json:"footer,omitempty"`    // small lines at the bottom
}

// footerLine is drawn as its parts joined by " · ", shrunk to fit the width.
type footerLine struct {
	Parts     []footerPart `json:"parts"`
	Fill      float64      `json:"fill,omitempty"`      // 0–1 capacity bar at the right edge; 0 hides it
	FillLabel string       `json:"fillLabel,omitempty"` // shown right of the bar, e.g. "24%"
}

type footerPart struct {
	Text string `json:"text"`
	Tone string `json:"tone,omitempty"` // "" (grey), "green", "yellow", "orange" or "red"
}

// plainLine is a footer line of grey parts.
func plainLine(texts ...string) footerLine {
	parts := make([]footerPart, len(texts))
	for i, text := range texts {
		parts[i] = footerPart{Text: text}
	}
	return footerLine{Parts: parts}
}

// graphSeries is one line; the menu scales the plot to the largest Peak among
// the visible series, so hiding a big one zooms in on the rest.
type graphSeries struct {
	Name      string    `json:"name"`  // stable key for hiding, e.g. "RAM"
	Label     string    `json:"label"` // legend text with the latest value, e.g. "RAM 64%"
	Values    []float64 `json:"values"`
	Peak      float64   `json:"peak"`
	PeakLabel string    `json:"peakLabel"`
}

// newVersionGraph is the last grey line of the menu: "llm-status v0.1.0". A block
// of its own, so it keeps the same distance as the blocks above it.
func newVersionGraph(version string) menuGraph {
	return menuGraph{Footer: []footerLine{plainLine("llm-status " + version)}}
}
