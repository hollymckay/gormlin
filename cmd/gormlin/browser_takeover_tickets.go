// Gormlin-native; nothing ported.
//
// browser_takeover.go is the operator takeover listener: a loopback HTTP
// listener, reached by an SSH forward, that admits one viewer holding both a
// single-use ticket minted for the current park of a session's tab and the
// operator credential from a 0600 file. One mutex orders park begin and end,
// ticket mint and consumption, the credential budget, the viewer slot and the
// native input unit, so no admission or grant outlives the state it checked.
package main

// browser_takeover_tickets.go covers viewer tickets and input grants.

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
)

// beginPark records that a call is parked on takeover for target.
func (l *takeoverListener) beginPark(target takeoverTarget) (*takeoverPark, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.parks[target] != nil {
		return nil, takeoverRefuse(takeoverParkActive)
	}
	p := &takeoverPark{target: target, done: make(chan struct{}), expires: l.now().Add(browserMCPTakeoverDeadline)}
	l.parks[target] = p
	return p, nil
}

// endPark ends p; its tickets and its viewer's claim stop admitting at once.
func (l *takeoverListener) endPark(p *takeoverPark) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !p.ended {
		close(p.done)
	}
	p.ended = true
	if l.parks[p.target] == p {
		delete(l.parks, p.target)
	}
}

func (l *takeoverListener) parkCurrentLocked(p *takeoverPark) bool {
	return p != nil && !p.ended && l.parks[p.target] == p
}

// mint issues a single-use ticket bound to p's target and to p itself.
func (l *takeoverListener) mint(p *takeoverPark) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.parkCurrentLocked(p) {
		return "", takeoverRefuse(takeoverParkNotCurrent)
	}
	now := l.now()
	for key, t := range l.tickets {
		if !l.parkCurrentLocked(t.park) || !now.Before(t.expires) {
			delete(l.tickets, key)
		}
	}
	if len(l.tickets) >= takeoverMaxTickets {
		return "", takeoverRefuse(takeoverTicketLimit)
	}
	ticket := rand.Text()
	l.tickets[sha256.Sum256([]byte(ticket))] = &takeoverTicket{park: p, expires: now.Add(takeoverTicketTTL)}
	return ticket, nil
}

// eligibleLocked returns the ticket's park when the ticket is live, for the
// current park, for target, and the viewer slot is free.
func (l *takeoverListener) eligibleLocked(key [sha256.Size]byte, target takeoverTarget) (*takeoverPark, error) {
	t := l.tickets[key]
	switch {
	case t == nil:
		return nil, takeoverRefuse(takeoverTicketUnknown)
	case !l.parkCurrentLocked(t.park):
		return nil, takeoverRefuse(takeoverParkNotCurrent)
	case t.park.target != target:
		return nil, takeoverRefuse(takeoverTicketTarget)
	case !l.now().Before(t.expires):
		return nil, takeoverRefuse(takeoverTicketExpired)
	}
	l.releaseEndedViewerLocked()
	if l.viewer != nil {
		return nil, takeoverRefuse(takeoverSlotTaken)
	}
	return t.park, nil
}

// admit checks the headers, then under the mutex checks the ticket and charges
// one attempt before comparing; on a match it re-checks the ticket and claims
// the slot and consumes the ticket under the same mutex hold.
func (l *takeoverListener) admit(a takeoverAdmission) (*takeoverViewer, error) {
	if err := l.checkHeaders(a.host, a.origins); err != nil {
		return nil, err
	}
	key := sha256.Sum256([]byte(a.ticket))
	l.mu.Lock()
	_, err := l.eligibleLocked(key, a.target)
	if err == nil && l.charged >= takeoverCredentialAttempts {
		err = takeoverRefuse(takeoverBudgetExhausted)
	}
	if err != nil {
		l.mu.Unlock()
		return nil, err
	}
	l.charged++
	l.mu.Unlock()

	if l.compareSeam != nil {
		l.compareSeam()
	}
	match := l.compareCredential(a.credential)

	l.mu.Lock()
	defer l.mu.Unlock()
	if !match {
		return nil, takeoverRefuse(takeoverCredentialRefused)
	}
	l.charged-- // a match returns its own charge; only failures stay counted
	park, err := l.eligibleLocked(key, a.target)
	if err != nil {
		return nil, err
	}
	delete(l.tickets, key)
	l.viewer = &takeoverViewer{park: park, held: a.hold}
	return l.viewer, nil
}

// compareCredential compares fixed-length digests in constant time.
func (l *takeoverListener) compareCredential(got []byte) bool {
	l.comparisons.Add(1)
	sum := sha256.Sum256(got)
	return subtle.ConstantTimeCompare(sum[:], l.credentialSum[:]) == 1
}

// releaseEndedViewerLocked frees the slot of an unheld viewer whose park has ended.
func (l *takeoverListener) releaseEndedViewerLocked() {
	if l.viewer != nil && !l.viewer.held && !l.parkCurrentLocked(l.viewer.park) {
		l.viewer = nil
	}
}

// endViewer revokes v's claim and frees the slot; its ticket stays consumed.
func (l *takeoverListener) endViewer(v *takeoverViewer) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.viewer == v {
		l.viewer = nil
	}
}

// grantNativeUnit grants one native input unit to v when v is the current
// claim, its park is current, and target is that park's target.
func (l *takeoverListener) grantNativeUnit(v *takeoverViewer, target takeoverTarget) (*takeoverNativeUnit, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if v == nil || l.viewer != v {
		return nil, takeoverRefuse(takeoverClaimRevoked)
	}
	if !l.parkCurrentLocked(v.park) {
		l.releaseEndedViewerLocked()
		return nil, takeoverRefuse(takeoverParkNotCurrent)
	}
	if v.park.target != target {
		return nil, takeoverRefuse(takeoverTicketTarget)
	}
	if l.unit != nil && l.unit.viewer == v {
		return nil, takeoverRefuse(takeoverUnitPending)
	}
	l.unit = &takeoverNativeUnit{viewer: v}
	return l.unit, nil
}

// deliverNativeUnit runs effect for u under the mutex only while u is the
// pending unit, its claim is current and its park is current; otherwise it
// cancels u, frees a revoked or ended claim's slot, and runs nothing.
func (l *takeoverListener) deliverNativeUnit(u *takeoverNativeUnit, effect func()) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if u == nil || l.unit != u {
		return takeoverRefuse(takeoverUnitResolved)
	}
	l.unit = nil
	if l.viewer != u.viewer {
		return takeoverRefuse(takeoverClaimRevoked)
	}
	if !l.parkCurrentLocked(u.viewer.park) {
		l.releaseEndedViewerLocked()
		return takeoverRefuse(takeoverParkNotCurrent)
	}
	effect()
	return nil
}

func (l *takeoverListener) stats() takeoverStats {
	l.mu.Lock()
	defer l.mu.Unlock()
	return takeoverStats{
		charged:     l.charged,
		comparisons: l.comparisons.Load(),
		tickets:     len(l.tickets),
		viewer:      l.viewer != nil,
		unitPending: l.unit != nil,
	}
}
