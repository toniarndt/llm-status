package llm

import (
	"encoding/json"
	"testing"
	"time"
)

func TestTokenSpeed(t *testing.T) {
	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	later := start.Add(2 * time.Second)
	tests := []struct {
		name     string
		previous slotSample
		current  slotSample
		want     float64
	}{
		{"same task", slotSample{task: 7, generating: true, tokens: 40, at: start}, slotSample{task: 7, generating: true, tokens: 400, at: later}, 180},
		{"first poll", slotSample{}, slotSample{task: 0, generating: true, tokens: 400, at: later}, 0},
		{"new task", slotSample{task: 7, generating: true, tokens: 40, at: start}, slotSample{task: 8, generating: true, tokens: 400, at: later}, 0},
		// Prompt and output tokens are different counters.
		{"prefill to generation", slotSample{task: 7, tokens: 3000, at: start}, slotSample{task: 7, generating: true, tokens: 5, at: later}, 0},
		{"counter went back", slotSample{task: 7, tokens: 400, at: start}, slotSample{task: 7, tokens: 40, at: later}, 0},
		{"same instant", slotSample{task: 7, tokens: 40, at: later}, slotSample{task: 7, tokens: 400, at: later}, 0},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := tokenSpeed(test.previous, test.current); got != test.want {
				t.Errorf("tokenSpeed() = %v, want %v", got, test.want)
			}
		})
	}
}

// Captured from llama-server (Ollama 0.40, llama3.2:1b): slot 0 mid-prefill,
// slot 1 generating, slot 2 idle after a request.
const llamaSlotsJSON = `[
	{"id": 0, "is_processing": true, "id_task": 389, "n_prompt_tokens": 1048, "n_prompt_tokens_processed": 512,
	 "n_prompt_tokens_cache": 24, "next_token": [{"has_next_token": false, "n_remain": 5, "n_decoded": 0}]},
	{"id": 1, "is_processing": true, "id_task": 16, "n_prompt_tokens": 3046, "n_prompt_tokens_processed": 3009,
	 "n_prompt_tokens_cache": 20, "next_token": [{"has_next_token": true, "n_remain": -1, "n_decoded": 17}]},
	{"id": 2, "is_processing": false, "id_task": 15, "n_prompt_tokens": 3068, "n_prompt_tokens_processed": 0,
	 "n_prompt_tokens_cache": 0, "next_token": [{"has_next_token": false, "n_remain": -1, "n_decoded": 0}]}
]`

func TestAddLlamaSlots(t *testing.T) {
	var slots []llamaSlot
	if err := json.Unmarshal([]byte(llamaSlotsJSON), &slots); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 29, 12, 0, 2, 0, time.UTC)
	previous := map[int]slotSample{
		0: {task: 389, tokens: 24, at: now.Add(-time.Second)},
		1: {task: 16, generating: true, tokens: 1, at: now.Add(-2 * time.Second)},
		2: {task: 15, generating: true, tokens: 30, at: now.Add(-2 * time.Second)},
	}
	model, samples := addLlamaSlots(Model{Name: "llama3.2:1b"}, slots, previous, now)

	// Cached plus processed prompt tokens; the prompt size is unknown.
	if len(model.Prefills) != 1 || model.Prefills[0] != (Prefill{Processed: 536, Speed: 512}) {
		t.Errorf("prefills = %+v, want 536 tokens at 512 t/s", model.Prefills)
	}
	if len(model.Generations) != 1 || model.Generations[0] != (Generation{Tokens: 17, Speed: 8}) {
		t.Errorf("generations = %+v, want 17 tokens at 8 t/s", model.Generations)
	}
	want := map[int]slotSample{
		0: {task: 389, tokens: 536, at: now},
		1: {task: 16, generating: true, tokens: 17, at: now},
	}
	if len(samples) != len(want) || samples[0] != want[0] || samples[1] != want[1] {
		t.Errorf("samples = %+v, want only the busy slots %+v", samples, want)
	}
}
