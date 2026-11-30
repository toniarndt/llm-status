package llm

import "time"

// llamaSlot is one request slot from llama-server's GET /slots. Prefill shows as
// a processing slot without decoded tokens. n_prompt_tokens is left out: it
// counts the tokens in the slot's cache (done plus the batch in flight, later
// the output too), so the prompt size is not known until prefill ends.
type llamaSlot struct {
	ID              int  `json:"id"`
	Processing      bool `json:"is_processing"`
	Task            int  `json:"id_task"`
	PromptProcessed int  `json:"n_prompt_tokens_processed"` // uncached prompt tokens done
	PromptCached    int  `json:"n_prompt_tokens_cache"`     // prompt tokens reused from the cache
	NextToken       []struct {
		Decoded int `json:"n_decoded"` // output tokens so far
	} `json:"next_token"`
}

func (s llamaSlot) decoded() int {
	if len(s.NextToken) == 0 {
		return 0
	}
	return s.NextToken[0].Decoded
}

// slotSample is what one poll saw of a busy slot; the next poll derives the
// speed from it, as /slots has counters but no speeds.
type slotSample struct {
	task       int
	generating bool
	tokens     int // prompt tokens done while prefilling, output tokens while generating
	at         time.Time
}

// tokenSpeed is the tokens per second between two samples of the same task and
// phase; 0 without a previous sample.
func tokenSpeed(previous, current slotSample) float64 {
	seconds := current.at.Sub(previous.at).Seconds()
	if previous.at.IsZero() || previous.task != current.task || previous.generating != current.generating ||
		seconds <= 0 || current.tokens < previous.tokens {
		return 0
	}
	return float64(current.tokens-previous.tokens) / seconds
}

// addLlamaSlots adds the busy slots of one runner to model. previous holds the
// samples of the last poll by slot ID; the returned map is the one for the next.
func addLlamaSlots(model Model, slots []llamaSlot, previous map[int]slotSample, now time.Time) (Model, map[int]slotSample) {
	samples := map[int]slotSample{}
	for _, slot := range slots {
		if !slot.Processing {
			continue
		}
		sample := slotSample{task: slot.Task, generating: slot.decoded() > 0, at: now}
		if sample.generating {
			sample.tokens = slot.decoded()
			model.Generations = append(model.Generations, Generation{Tokens: sample.tokens, Speed: tokenSpeed(previous[slot.ID], sample)})
		} else {
			// Total stays 0: the prompt size is unknown until prefill ends.
			sample.tokens = slot.PromptCached + slot.PromptProcessed
			model.Prefills = append(model.Prefills, Prefill{Processed: sample.tokens, Speed: tokenSpeed(previous[slot.ID], sample)})
		}
		samples[slot.ID] = sample
	}
	return model, samples
}
