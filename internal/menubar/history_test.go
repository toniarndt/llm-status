package menubar

import "testing"

func TestHistoryPush(t *testing.T) {
	h := newHistory()
	for i := range historyLength + 5 {
		h.push(float64(i))
	}
	if len(h.values) != historyLength {
		t.Fatalf("len = %d, want %d", len(h.values), historyLength)
	}
	if first, last := h.values[0], h.values[historyLength-1]; first != 5 || last != historyLength+4 {
		t.Errorf("values span %v..%v, want 5..%d", first, last, historyLength+4)
	}
}
