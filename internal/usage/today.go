package usage

import "time"

// Day membership follows the summary's admission time, not the ledger's
// finish month. A reader may pin a state past midnight; the book does not.
type dayRequests struct {
	start, end time.Time
	rows       map[*entry]*attemptState
}

func localDay() dayRequests {
	y, m, d := time.Now().Date()
	start := time.Date(y, m, d, 0, 0, 0, 0, time.Local)
	return dayRequests{start.UTC(), start.AddDate(0, 0, 1).UTC(), make(map[*entry]*attemptState)}
}
func (d dayRequests) contains(t time.Time) bool { return !t.Before(d.start) && t.Before(d.end) }
func (b *book) rollDay() {
	if !b.today.contains(time.Now()) {
		b.today = localDay()
	}
}
func (b *book) remember(e *entry, st *attemptState) {
	if b.today.contains(e.Admitted) {
		b.today.rows[e] = st
	}
}
