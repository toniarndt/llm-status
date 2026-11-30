package menubar

import (
	"fmt"
	"time"
)

const gibibyte = 1 << 30 // model memory, counted like Activity Monitor

// llmColumn is an LLM column of the menu bar: a model or project over what it does.
type llmColumn struct {
	Label string `json:"label"` // "Qwen3.8-27B", a coding agent's project, or "LLM" when no model works
	Value string `json:"value"` // "PP 41% 31K/77K", "GEN 2.5K 65t/s", "idle"…
	Tone  string `json:"tone,omitempty"`
	// Reserve lists the widest texts the column can show; it keeps the width of
	// the widest, so it does not jump while the numbers change.
	Reserve []string `json:"reserve"`
}

// statusBarTexts is the menu bar item, sent to AppKit as JSON. A tone marks a
// column's value: "green" colors LLM activity and "yellow" a model that is
// loading or stalled.
type statusBarTexts struct {
	LLM []llmColumn `json:"llm"` // up to two working models, or one "LLM" column
}

func formatPercent(value float64) string {
	return fmt.Sprintf("%.0f%%", value)
}

// formatRate keeps rates to at most three digits: 0.4K, 12K, 1.5M, 230M.
func formatRate(bytesPerSecond float64) string {
	units := []string{"K", "M", "G"}
	value := bytesPerSecond / 1000
	unit := 0
	// 999.5 and 9.95 are the points where rounding would add a digit.
	for value >= 999.5 && unit < len(units)-1 {
		value /= 1000
		unit++
	}
	if value < 9.95 {
		return fmt.Sprintf("%.1f%s", value, units[unit])
	}
	return fmt.Sprintf("%.0f%s", value, units[unit])
}

// formatCount keeps counts to at most three digits: 412, 6.8K, 30K, 2.9M.
func formatCount(value float64) string {
	if value < 999.5 {
		return fmt.Sprintf("%.0f", value)
	}
	return formatRate(value)
}

func formatGB(bytes uint64) string {
	return fmt.Sprintf("%.1f GB", float64(bytes)/gibibyte)
}

// formatSeconds: "8s", "2m 5s".
func formatSeconds(seconds float64) string {
	total := int(seconds + 0.5)
	if total < 60 {
		return fmt.Sprintf("%ds", total)
	}
	return fmt.Sprintf("%dm %ds", total/60, total%60)
}

func formatAmount(part, total uint64, unit float64) string {
	return fmt.Sprintf("%.1f/%.1f GB", float64(part)/unit, float64(total)/unit)
}

// formatUptime keeps the two largest units: "3d 4h", "4h 12m", "12m".
func formatUptime(uptime time.Duration) string {
	minutes := int(uptime.Minutes())
	days, hours := minutes/(24*60), minutes/60%24
	switch {
	case days > 0:
		return fmt.Sprintf("%dd %dh", days, hours)
	case hours > 0:
		return fmt.Sprintf("%dh %dm", hours, minutes%60)
	default:
		return fmt.Sprintf("%dm", minutes)
	}
}
