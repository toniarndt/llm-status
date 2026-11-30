package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// omlx reads an oMLX server (github.com/jundot/omlx). /api/status has the
// session totals, /admin/api/activity the live prefill and generation rows.
// Both accept the server's API key, which is read from its settings.json.
type omlx struct {
	client *http.Client
	// settingsPath returns the settings.json to read; replaced in tests.
	settingsPath func() (string, error)
}

func newOMLX() *omlx {
	return &omlx{client: &http.Client{}, settingsPath: omlxSettingsPath}
}

// omlxSettingsPath follows oMLX's own lookup: OMLX_BASE_PATH, then the app's
// bootstrap file, then ~/.omlx. llm-status runs as a LaunchAgent, which does
// not see shell variables, so the bootstrap file matters for the app.
func omlxSettingsPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("oMLX settings: %w", err)
	}
	base := os.Getenv("OMLX_BASE_PATH")
	if base == "" {
		raw, err := os.ReadFile(filepath.Join(home, "Library", "Application Support", "oMLX", "base-path"))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("oMLX base path: %w", err)
		}
		base = strings.TrimSpace(string(raw))
	}
	if base == "" {
		return filepath.Join(home, ".omlx", "settings.json"), nil
	}
	if rest, ok := strings.CutPrefix(base, "~"); ok {
		base = home + rest
	}
	return filepath.Join(base, "settings.json"), nil
}

type omlxSettings struct {
	Server struct {
		Port int `json:"port"`
	} `json:"server"`
	Auth struct {
		APIKey string `json:"api_key"`
	} `json:"auth"`
}

// config is read on every poll: it is a small local file, and this way a
// changed port or key is picked up without a restart.
func (o *omlx) config() (baseURL, apiKey string, err error) {
	path, err := o.settingsPath()
	if err != nil {
		return "", "", err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", "", errNotInstalled
	}
	if err != nil {
		return "", "", fmt.Errorf("oMLX settings: %w", err)
	}
	var settings omlxSettings
	if err := json.Unmarshal(data, &settings); err != nil {
		return "", "", fmt.Errorf("oMLX settings: %w", err)
	}
	port := settings.Server.Port
	if port == 0 {
		port = 8000
	}
	// Always loopback: the key must never leave this Mac, even when oMLX
	// listens on all interfaces.
	return fmt.Sprintf("http://127.0.0.1:%d", port), settings.Auth.APIKey, nil
}

type omlxStatus struct {
	Version           string  `json:"version"`
	ModelMemoryUsed   uint64  `json:"model_memory_used"`
	ModelMemoryMax    *uint64 `json:"model_memory_max"`
	TotalPromptTokens uint64  `json:"total_prompt_tokens"`
	TotalCompletion   uint64  `json:"total_completion_tokens"`
	TotalCachedTokens uint64  `json:"total_cached_tokens"`
	CacheEfficiency   float64 `json:"cache_efficiency"`
	AvgPrefillTPS     float64 `json:"avg_prefill_tps"`
	AvgGenerationTPS  float64 `json:"avg_generation_tps"`
}

type omlxActivity struct {
	ActiveModels struct {
		MemoryPressure struct {
			Enabled bool   `json:"enabled"`
			Level   string `json:"pressure_level"`
		} `json:"memory_pressure"`
		Models []struct {
			ID          string   `json:"id"`
			ActualSize  uint64   `json:"actual_size"`
			EstimatedSz uint64   `json:"estimated_size"`
			IsLoading   bool     `json:"is_loading"`
			Waiting     int      `json:"waiting_requests"`
			IdleSeconds *float64 `json:"idle_seconds"`
			TTLSeconds  *float64 `json:"ttl_remaining_seconds"`
			Prefilling  []struct {
				Processed    int      `json:"processed"`
				Total        int      `json:"total"`
				Speed        float64  `json:"speed"`
				ETA          *float64 `json:"eta"`
				Phase        string   `json:"phase"`
				PromptTokens int      `json:"prompt_tokens"`
				CachedTokens int      `json:"cached_tokens"`
			} `json:"prefilling"`
			Generating []struct {
				Tokens         int      `json:"generated_tokens"`
				Speed          *float64 `json:"tokens_per_second"`
				SinceLastToken *float64 `json:"last_activity_age_seconds"`
			} `json:"generating"`
		} `json:"models"`
	} `json:"active_models"`
}

func (o *omlx) read(ctx context.Context) (Server, error) {
	baseURL, apiKey, err := o.config()
	if err != nil {
		return Server{}, err
	}
	var status omlxStatus
	if err := getJSON(ctx, o.client, baseURL+"/api/status", apiKey, &status); err != nil {
		return Server{}, fmt.Errorf("oMLX status: %w", err)
	}
	var activity omlxActivity
	if err := getJSON(ctx, o.client, baseURL+"/admin/api/activity", apiKey, &activity); err != nil {
		return Server{}, fmt.Errorf("oMLX activity: %w", err)
	}
	return omlxServer(status, activity), nil
}

func omlxServer(status omlxStatus, activity omlxActivity) Server {
	server := Server{
		Name:               strings.TrimSpace("oMLX " + status.Version),
		Live:               true,
		MemoryUsed:         status.ModelMemoryUsed,
		HasTotals:          true,
		PromptTokens:       status.TotalPromptTokens,
		CompletionTokens:   status.TotalCompletion,
		CachedTokens:       status.TotalCachedTokens,
		CacheEfficiency:    status.CacheEfficiency,
		AvgPrefillSpeed:    status.AvgPrefillTPS,
		AvgGenerationSpeed: status.AvgGenerationTPS,
	}
	if status.ModelMemoryMax != nil {
		server.MemoryLimit = *status.ModelMemoryMax
	}
	if pressure := activity.ActiveModels.MemoryPressure; pressure.Enabled {
		server.MemoryPressure = pressure.Level
	}
	for _, m := range activity.ActiveModels.Models {
		model := Model{Name: m.ID, Size: m.ActualSize, Loading: m.IsLoading, Waiting: m.Waiting}
		if model.Size == 0 {
			model.Size = m.EstimatedSz
		}
		for _, p := range m.Prefilling {
			// The tracker counts only the uncached suffix; add the cached
			// prefix back so the progress matches the whole prompt, like oMLX's
			// own progress events. SpecPrefill phases count other tokens.
			prefill := Prefill{Processed: p.Processed, Total: p.Total, Speed: p.Speed}
			if (p.Phase == "" || p.Phase == "prefill") && p.PromptTokens > 0 && p.Total > 0 {
				cached := min(p.CachedTokens, p.PromptTokens)
				prefill.Total = p.PromptTokens
				prefill.Processed = cached + (p.PromptTokens-cached)*p.Processed/p.Total
			}
			if p.ETA != nil {
				prefill.ETA = *p.ETA
			}
			model.Prefills = append(model.Prefills, prefill)
		}
		for _, g := range m.Generating {
			generation := Generation{Tokens: g.Tokens}
			if g.Speed != nil {
				generation.Speed = *g.Speed
			}
			if g.SinceLastToken != nil {
				generation.SinceLastToken = time.Duration(*g.SinceLastToken * float64(time.Second))
			}
			model.Generations = append(model.Generations, generation)
		}
		if m.IdleSeconds != nil && !model.Busy() {
			model.Idle = time.Duration(*m.IdleSeconds * float64(time.Second))
		}
		if m.TTLSeconds != nil {
			model.ExpiresIn = time.Duration(*m.TTLSeconds * float64(time.Second))
		}
		server.Models = append(server.Models, model)
	}
	return server
}
