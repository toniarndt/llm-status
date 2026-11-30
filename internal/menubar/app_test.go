package menubar

import (
	"testing"
	"time"

	"github.com/toniarndt/llm-status/internal/llm"
)

// Between two readings the bar is redrawn with the times moved on, so a coding
// agent's timer counts every second; the reading itself stays unchanged.
func TestAgeStatus(t *testing.T) {
	status := llm.Status{Servers: []llm.Server{{Name: "Claude Code", Models: []llm.Model{
		{Name: "app · opus-5-5", Generations: []llm.Generation{{Elapsed: 12 * time.Second}}},
		{Name: "mac-status · opus-5-5", Idle: 3 * time.Second, Finished: llm.Generation{Elapsed: 14 * time.Second, Speed: 92}},
		{Name: "llama3.2:1b", Generations: []llm.Generation{{Tokens: 412, Speed: 65}}},
	}}}}
	aged := ageStatus(status, time.Second)
	models := aged.Servers[0].Models
	if got := models[0].Generations[0].Elapsed; got != 13*time.Second {
		t.Errorf("busy Elapsed = %v, want 13s", got)
	}
	if got := models[1].Idle; got != 4*time.Second {
		t.Errorf("Idle = %v, want 4s", got)
	}
	if got := models[1].Finished.Elapsed; got != 14*time.Second {
		t.Errorf("finished Elapsed = %v, want unchanged 14s", got)
	}
	if got := models[2].Generations[0]; got != (llm.Generation{Tokens: 412, Speed: 65}) {
		t.Errorf("generation without a time = %+v, want unchanged", got)
	}
	if got := status.Servers[0].Models[0].Generations[0].Elapsed; got != 12*time.Second {
		t.Errorf("original Elapsed = %v, want unchanged 12s", got)
	}
}
