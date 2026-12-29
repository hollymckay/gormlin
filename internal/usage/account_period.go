package usage

import (
	"context"
	"errors"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const accountPeriodBatchSize = 256

// CaptureAccountPeriod streams canonical account attempts from a single pinned
// snapshot. It intentionally has no summary API's 10,000-row ceiling.
func (s *Store) CaptureAccountPeriod(ctx context.Context, q seam.UsageAccountPeriodQuery, consume func([]seam.UsageAttemptView) error) (seam.UsageScopeSnapshot, error) {
	if q.AccountID == "" || q.VendorID == "" || consume == nil || !utc(q.WindowStart) || !utc(q.WindowEnd) || !q.WindowEnd.After(q.WindowStart) {
		return seam.UsageScopeSnapshot{}, errors.New("usage account-period capture requires exact account, vendor, and nonempty UTC bounds")
	}
	snapshot := seam.UsageScopeSnapshot{AccountID: q.AccountID, VendorID: q.VendorID,
		WindowStart: q.WindowStart.UTC(), WindowEnd: q.WindowEnd.UTC(), CapturedAt: time.Now().UTC()}
	// The book is read once; the snapshot is that moment (no revision counter).
	refs := s.windowRefs(seam.UsageFilter{AccountID: q.AccountID}, q.WindowStart, q.WindowEnd)
	orderRefs(refs)
	for start := 0; start < len(refs); start += accountPeriodBatchSize {
		if err := ctx.Err(); err != nil {
			return seam.UsageScopeSnapshot{}, err
		}
		end := min(start+accountPeriodBatchSize, len(refs))
		states, err := s.attempts.read(ctx, refs[start:end])
		if err != nil {
			return seam.UsageScopeSnapshot{}, err
		}
		batch := make([]seam.UsageAttemptView, 0, end-start)
		for _, st := range states {
			view := st.view
			accountID := view.Attribution.SelectedBinding.AccountID
			if route := view.Attribution.SelectedRouteModel; route != nil {
				accountID = route.AccountID
			}
			if accountID == "" || accountID != q.AccountID {
				snapshot.MismatchedAccountAttempts++
				continue
			}
			if view.Attribution.Metadata.VendorID != q.VendorID {
				snapshot.MismatchedVendorAttempts++
				continue
			}
			snapshot.Attempts++
			batch = append(batch, view)
		}
		if len(batch) > 0 {
			if err := consume(batch); err != nil {
				return seam.UsageScopeSnapshot{}, err
			}
		}
	}
	s.log.Debug("usage: account period captured", "module", "usage", "account_id", q.AccountID, "attempts", snapshot.Attempts)
	return snapshot, nil
}

func utc(value time.Time) bool { return !value.IsZero() && value.Location() == time.UTC }
