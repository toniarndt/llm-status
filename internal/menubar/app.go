// Package menubar shows the LLM activity in the macOS menu bar: a compact item
// in the bar itself and the LLM block in its menu.
package menubar

import (
	"time"

	"github.com/toniarndt/llm-status/internal/llm"
)

const updateInterval = 2 * time.Second

// Run shows the menu bar item, with version at the bottom of its menu, and
// blocks forever. AppKit needs the main thread,
// which this package locks in its init, so call Run from main.
func Run(version string) {
	go updateLoop(version)
	runStatusBar()
}

func updateLoop(version string) {
	monitor := llm.NewMonitor()
	generation, prefill := newHistory(), newHistory()
	setGraph(versionGraphIndex, newVersionGraph(version))
	ticker := time.NewTicker(updateInterval)
	for range ticker.C {
		status := monitor.Read()
		generation.push(status.GenerationSpeed())
		prefill.push(status.PrefillSpeed())
		setStatus(statusBarTexts{LLM: llmBarColumns(status, time.Now())})
		setGraph(llmGraphIndex, newLLMGraph(generation, prefill, status))
	}
}
