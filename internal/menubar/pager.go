package menubar

import "time"

// barPager remembers which page of LLM columns the menu bar shows, so paging
// starts at the first page and each page stays for rotateEvery, however the
// clock and the number of pages fall. The zero value shows the first page.
type barPager struct {
	current int
	shownAt time.Time // when the current page was first shown; zero while not paging
}

// page is the page to show now out of pages.
func (p *barPager) page(pages int, now time.Time) int {
	if pages <= 1 {
		*p = barPager{}
		return 0
	}
	switch {
	case p.shownAt.IsZero() || p.current >= pages:
		p.current, p.shownAt = 0, now
	case now.Sub(p.shownAt) >= rotateEvery:
		p.current, p.shownAt = (p.current+1)%pages, now
	}
	return p.current
}
