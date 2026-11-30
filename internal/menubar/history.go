package menubar

// historyLength covers 2 minutes at the 2-second update interval.
const historyLength = 60

// history holds the last historyLength values, oldest first. It starts filled
// with zeros, so a graph always spans the full width.
type history struct {
	values []float64
}

func newHistory() history {
	return history{values: make([]float64, historyLength)}
}

func (h *history) push(value float64) {
	h.values = append(h.values[1:], value)
}

func (h *history) latest() float64 {
	return h.values[len(h.values)-1]
}
