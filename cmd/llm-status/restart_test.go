package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRemoved(t *testing.T) {
	dir := t.TempDir()
	existing := filepath.Join(dir, "llm-status")
	if err := os.WriteFile(existing, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		path string
		want bool
	}{
		{"existing executable", existing, false},
		{"deleted version", filepath.Join(dir, "0.1.0", "llm-status"), true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := removed(test.path); got != test.want {
				t.Errorf("removed(%q) = %v, want %v", test.path, got, test.want)
			}
		})
	}
}
