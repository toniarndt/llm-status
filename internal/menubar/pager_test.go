package menubar

import (
	"testing"
	"time"
)

// Paging starts at the first page, shows each page for rotateEvery and starts
// over when fewer pages remain than the one shown.
func TestBarPager(t *testing.T) {
	start := time.Unix(1_800_000_003, 0) // not on a rotateEvery boundary
	steps := []struct {
		name  string
		pages int
		after time.Duration
		want  int
	}{
		{"paging starts at the first page", 3, 0, 0},
		{"page stays until rotateEvery passed", 3, rotateEvery - time.Second, 0},
		{"next page after rotateEvery", 3, rotateEvery, 1},
		{"third page", 3, 2 * rotateEvery, 2},
		{"wraps to the first page", 3, 3 * rotateEvery, 0},
		{"one page: no paging", 1, 3*rotateEvery + time.Second, 0},
		{"paging again starts at the first page", 2, 3*rotateEvery + 2*time.Second, 0},
		{"second page", 2, 4*rotateEvery + 2*time.Second, 1},
		{"fewer pages than the one shown: first page", 1, 4*rotateEvery + 3*time.Second, 0},
	}
	var pager barPager
	for _, step := range steps {
		if got := pager.page(step.pages, start.Add(step.after)); got != step.want {
			t.Errorf("%s: page = %d, want %d", step.name, got, step.want)
		}
	}
}
