package usage

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// allowanceAccount is one subscription account's reading folded out of the book.
// label and vendor come from the account's newest-admitted attempt (a reading,
// not a window of history); the allowance is the newest observation any of the
// account's attempts carried, so an older admission may still update it without
// restoring an old label.
type allowanceAccount struct {
	row           *seam.AccountAllowance
	labelAt       time.Time
	labelAttempt  seam.OpaqueID
	allowanceAt   time.Time
	allowanceAtBy time.Time
	allowanceBy   seam.OpaqueID
}

// newestAdmission reports whether (at, id) is newer than the folded (at, id):
// same order as the book's newest-admission-first listing.
func newestAdmission(at time.Time, id seam.OpaqueID, thanAt time.Time, thanID seam.OpaqueID) bool {
	if thanID == "" {
		return true
	}
	if !at.Equal(thanAt) {
		return at.After(thanAt)
	}
	return id > thanID
}

// Only the newest label and observation can contribute, independently.
func (s *Store) accountAllowances(ctx context.Context) ([]seam.AccountAllowance, error) {
	b := s.attempts
	b.mu.RLock()
	var refs []reference
	for id, e := range b.labels {
		refs = append(refs, b.ref(e.ID))
		if a := b.allowances[id]; a != nil && a.ID != e.ID {
			refs = append(refs, b.ref(a.ID))
		}
	}
	for _, st := range b.attempts {
		if strings.Contains(st.view.Attribution.Metadata.IntendedClass, "subscription") {
			refs = append(refs, reference{live: st})
		}
	}
	b.mu.RUnlock()
	states, err := b.read(ctx, refs)
	if err != nil {
		return nil, err
	}
	byAccount := map[seam.OpaqueID]*allowanceAccount{}
	for _, st := range states {
		a := st.view.Attribution
		id := a.SelectedBinding.AccountID
		account := byAccount[id]
		if account == nil {
			account = &allowanceAccount{row: &seam.AccountAllowance{AccountID: id}}
			byAccount[id] = account
		}
		if newestAdmission(a.AdmittedAt, a.AttemptID, account.labelAt, account.labelAttempt) {
			account.labelAt, account.labelAttempt = a.AdmittedAt, a.AttemptID
			account.row.AccountLabel, account.row.VendorID = a.Metadata.AccountLabel, a.Metadata.VendorID
		}
		o := st.view.LastObservation
		if o == nil || o.Allowance == nil {
			continue
		}
		if o.ObservedAt.After(account.allowanceAt) ||
			(o.ObservedAt.Equal(account.allowanceAt) && newestAdmission(a.AdmittedAt, a.AttemptID, account.allowanceAtBy, account.allowanceBy)) {
			observed := o.ObservedAt
			account.allowanceAt, account.allowanceAtBy, account.allowanceBy = observed, a.AdmittedAt, a.AttemptID
			// The allowance leaves the store in the reply, so copy it.
			account.row.ObservedAt, account.row.Allowance = &observed, cloneUsageData(o.Allowance)
		}
	}
	out := make([]seam.AccountAllowance, 0, len(byAccount))
	for _, account := range byAccount {
		out = append(out, *account.row)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].AccountLabel != out[j].AccountLabel {
			return out[i].AccountLabel < out[j].AccountLabel
		}
		return out[i].AccountID < out[j].AccountID
	})
	return out, nil
}
