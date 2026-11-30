package menubar

import (
	"testing"
	"time"
)

func TestFormatRate(t *testing.T) {
	tests := []struct {
		bytesPerSecond float64
		want           string
	}{
		{0, "0.0K"},
		{400, "0.4K"},
		{9_940, "9.9K"},
		{9_960, "10K"},
		{999_400, "999K"},
		{999_600, "1.0M"},
		{1_500_000, "1.5M"},
		{230_000_000, "230M"},
		{2_000_000_000, "2.0G"},
	}
	for _, test := range tests {
		t.Run(test.want, func(t *testing.T) {
			if got := formatRate(test.bytesPerSecond); got != test.want {
				t.Errorf("formatRate(%v) = %q, want %q", test.bytesPerSecond, got, test.want)
			}
		})
	}
}

func TestFormatCount(t *testing.T) {
	tests := []struct {
		value float64
		want  string
	}{
		{0, "0"},
		{412, "412"},
		{999.4, "999"},
		{999.5, "1.0K"},
		{6815.7, "6.8K"},
		{30_100, "30K"},
		{2_891_739, "2.9M"},
	}
	for _, test := range tests {
		t.Run(test.want, func(t *testing.T) {
			if got := formatCount(test.value); got != test.want {
				t.Errorf("formatCount(%v) = %q, want %q", test.value, got, test.want)
			}
		})
	}
}

func TestFormatUptime(t *testing.T) {
	tests := []struct {
		uptime time.Duration
		want   string
	}{
		{12 * time.Minute, "12m"},
		{4*time.Hour + 12*time.Minute, "4h 12m"},
		{3*24*time.Hour + 4*time.Hour + 59*time.Minute, "3d 4h"},
	}
	for _, test := range tests {
		t.Run(test.want, func(t *testing.T) {
			if got := formatUptime(test.uptime); got != test.want {
				t.Errorf("formatUptime(%v) = %q, want %q", test.uptime, got, test.want)
			}
		})
	}
}
