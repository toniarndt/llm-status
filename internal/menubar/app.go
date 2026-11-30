// Package menubar shows the LLM activity in the macOS menu bar: a compact item
// in the bar itself and the LLM block in its menu.
package menubar

import (
	"slices"
	"time"

	"github.com/toniarndt/llm-status/internal/llm"
)

// updateInterval is how often the servers are read; a busy oMLX can take over
// a second to answer.
const updateInterval = 2 * time.Second

// redrawInterval is how often the menu bar is drawn, so a request's time counts
// up by the second between two readings.
const redrawInterval = time.Second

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
	ticker := time.NewTicker(redrawInterval)
	var status llm.Status
	var readAt time.Time
	var pager barPager
	for tick := 0; ; tick++ {
		now := <-ticker.C
		if tick%int(updateInterval/redrawInterval) == 0 {
			// The providers take their times at the start of the reading.
			status, readAt = monitor.Read(), now
			generation.push(status.GenerationSpeed())
			prefill.push(status.PrefillSpeed())
			setGraph(llmGraphIndex, newLLMGraph(generation, prefill, status))
		}
		setStatus(statusBarTexts{LLM: llmBarColumns(ageStatus(status, now.Sub(readAt)), &pager, now)})
	}
}

// ageStatus is the status as it would read later by the given time: the times
// of coding agents' requests in progress and of idle models move on. The rest
// (tokens, speeds) is only known from the next reading. The status is not changed.
func ageStatus(status llm.Status, by time.Duration) llm.Status {
	aged := status
	aged.Servers = slices.Clone(status.Servers)
	for i := range aged.Servers {
		models := slices.Clone(aged.Servers[i].Models)
		for j := range models {
			model := &models[j]
			if model.Idle > 0 {
				model.Idle += by
			}
			model.Generations = slices.Clone(model.Generations)
			for k := range model.Generations {
				if model.Generations[k].Elapsed > 0 {
					model.Generations[k].Elapsed += by
				}
			}
		}
		aged.Servers[i].Models = models
	}
	return aged
}
