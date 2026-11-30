package menubar

import (
	"slices"
	"strings"
	"testing"
)

func seriesLabels(graph menuGraph) []string {
	labels := make([]string, len(graph.Series))
	for i, series := range graph.Series {
		labels[i] = series.Label
	}
	return labels
}

// footerTexts flattens footer lines to "part · part" strings, tones as "text(tone)".
func footerTexts(graph menuGraph) []string {
	lines := make([]string, len(graph.Footer))
	for i, line := range graph.Footer {
		parts := make([]string, len(line.Parts))
		for j, part := range line.Parts {
			parts[j] = part.Text
			if part.Tone != "" {
				parts[j] += "(" + part.Tone + ")"
			}
		}
		lines[i] = strings.Join(parts, " · ")
	}
	return lines
}

// headerTexts flattens header parts like footerTexts does.
func headerTexts(graph menuGraph) string {
	return footerTexts(menuGraph{Footer: []footerLine{{Parts: graph.Header}}})[0]
}

func TestNewVersionGraph(t *testing.T) {
	graph := newVersionGraph("v0.3.0")
	if graph.Title != "" || !slices.Equal(footerTexts(graph), []string{"llm-status v0.3.0"}) {
		t.Errorf("newVersionGraph() = %q %q, want no title and [llm-status v0.3.0]", graph.Title, footerTexts(graph))
	}
}
