//go:build unix

package main

// browser_takeover_test.go covers takeover admission.

import (
	"testing"
	"time"
)

// Only the credential holder with a live ticket for the exact current
// park admits, once, as the sole viewer, and native input follows that claim.
func TestBrowserTakeoverAdmission(t *testing.T) {
	t.Run("lifecycle", func(t *testing.T) {
		l, clock := startTestTakeover(t)
		if _, err := l.mint(nil); err == nil {
			t.Fatal("mint without a park succeeded")
		}
		ended := beginTestPark(t, l)
		l.endPark(ended)
		_, err := l.mint(ended)
		takeoverRefusedWith(t, err, takeoverParkNotCurrent)

		p := beginTestPark(t, l)
		ticket := mintTestTicket(t, l, p)
		for _, target := range []takeoverTarget{{"ses-b", "tab-1"}, {"ses-a", "tab-2"}} {
			a := takeoverValid(l, ticket, takeoverTestCredential)
			a.target = target
			_, err := l.admit(a)
			takeoverRefusedWith(t, err, takeoverTicketTarget, ticket)
		}
		clock.advance(takeoverTicketTTL)
		_, err = l.admit(takeoverValid(l, ticket, takeoverTestCredential))
		takeoverRefusedWith(t, err, takeoverTicketExpired, ticket)

		ticket = mintTestTicket(t, l, p)
		clock.advance(takeoverTicketTTL - time.Second)
		v, err := l.admit(takeoverValid(l, ticket, takeoverTestCredential))
		if err != nil {
			t.Fatalf("live ticket refused: %v", err)
		}
		l.endViewer(v)
		_, err = l.admit(takeoverValid(l, ticket, takeoverTestCredential))
		takeoverRefusedWith(t, err, takeoverTicketUnknown, ticket)
		if s := l.stats(); s.charged != 0 || s.comparisons != 1 {
			t.Fatalf("lifecycle refusals spent attempts: %+v", s)
		}

		old := mintTestTicket(t, l, p)
		l.endPark(p)
		p2 := beginTestPark(t, l)
		_, err = l.admit(takeoverValid(l, old, takeoverTestCredential))
		takeoverRefusedWith(t, err, takeoverParkNotCurrent, old)
		if _, err := l.admit(takeoverValid(l, mintTestTicket(t, l, p2), takeoverTestCredential)); err != nil {
			t.Fatalf("new ticket after re-park refused: %v", err)
		}
	})

	t.Run("park end races claim", func(t *testing.T) {
		l, _ := startTestTakeover(t)
		r := holdTakeoverCompares(t, l)
		p := beginTestPark(t, l)
		ch := admitAsync(l, takeoverValid(l, mintTestTicket(t, l, p), takeoverTestCredential))
		release := r.wait(t)
		l.endPark(p)
		close(release)
		res := waitTakeoverResult(t, ch)
		takeoverRefusedWith(t, res.err, takeoverParkNotCurrent)
		if s := l.stats(); s.viewer || s.charged != 0 {
			t.Fatalf("park end before claim left %+v", s)
		}

		p = beginTestPark(t, l)
		ch = admitAsync(l, takeoverValid(l, mintTestTicket(t, l, p), takeoverTestCredential))
		close(r.wait(t))
		if res := waitTakeoverResult(t, ch); res.err != nil {
			t.Fatalf("claim before park end refused: %v", res.err)
		}
		l.endPark(p)
	})

	t.Run("viewer claim orders", func(t *testing.T) {
		for _, firstWins := range []bool{true, false} {
			l, _ := startTestTakeover(t)
			r := holdTakeoverCompares(t, l)
			p := beginTestPark(t, l)
			chA := admitAsync(l, takeoverValid(l, mintTestTicket(t, l, p), takeoverTestCredential))
			relA := r.wait(t)
			chB := admitAsync(l, takeoverValid(l, mintTestTicket(t, l, p), takeoverTestCredential))
			relB := r.wait(t)
			winRel, winCh, loseRel, loseCh := relA, chA, relB, chB
			if !firstWins {
				winRel, winCh, loseRel, loseCh = relB, chB, relA, chA
			}
			close(winRel)
			win := waitTakeoverResult(t, winCh)
			if win.err != nil {
				t.Fatalf("first claim refused: %v", win.err)
			}
			close(loseRel)
			takeoverRefusedWith(t, waitTakeoverResult(t, loseCh).err, takeoverSlotTaken)
			l.endViewer(win.viewer)
			l.compareSeam = nil
			if _, err := l.admit(takeoverValid(l, mintTestTicket(t, l, p), takeoverTestCredential)); err != nil {
				t.Fatalf("fresh ticket after release refused: %v", err)
			}
		}
	})

	t.Run("credential cap", func(t *testing.T) {
		l, _ := startTestTakeover(t)
		p := beginTestPark(t, l)
		first := mintTestTicket(t, l, p)
		const spent = 2
		for range spent {
			_, err := l.admit(takeoverValid(l, first, "wrong"))
			takeoverRefusedWith(t, err, takeoverCredentialRefused, first)
		}
		remaining := takeoverCredentialAttempts - spent
		r := holdTakeoverCompares(t, l)
		racers := remaining + 3
		results := make(chan takeoverResult, racers)
		for range racers {
			a := takeoverValid(l, mintTestTicket(t, l, p), "wrong")
			go func() {
				v, err := l.admit(a)
				results <- takeoverResult{v, err}
			}()
		}
		var held []chan struct{}
		refused := 0
		for len(held)+refused < racers {
			select {
			case rel := <-r.arrived:
				held = append(held, rel)
			case res := <-results:
				takeoverRefusedWith(t, res.err, takeoverBudgetExhausted)
				refused++
			case <-time.After(5 * time.Second):
				t.Fatalf("racers stalled: %d held, %d refused", len(held), refused)
			}
		}
		if len(held) != remaining {
			t.Fatalf("%d racers reached a comparison, want the remaining allowance %d", len(held), remaining)
		}
		if s := l.stats(); s.charged != takeoverCredentialAttempts || s.comparisons != spent {
			t.Fatalf("while held: %+v, want %d charged and %d comparisons", s, takeoverCredentialAttempts, spent)
		}
		for _, rel := range held {
			close(rel)
		}
		for range held {
			takeoverRefusedWith(t, waitTakeoverResult(t, results).err, takeoverCredentialRefused)
		}
		l.compareSeam = nil
		fresh := mintTestTicket(t, l, p)
		_, err := l.admit(takeoverValid(l, fresh, takeoverTestCredential))
		takeoverRefusedWith(t, err, takeoverBudgetExhausted, fresh)
		if s := l.stats(); s.charged != takeoverCredentialAttempts || s.comparisons != takeoverCredentialAttempts {
			t.Fatalf("after cap: %+v, want exactly %d comparisons", s, takeoverCredentialAttempts)
		}
	})

	t.Run("native unit", func(t *testing.T) {
		l, _ := startTestTakeover(t)
		claim := func() (*takeoverPark, *takeoverViewer) {
			t.Helper()
			p := beginTestPark(t, l)
			v, err := l.admit(takeoverValid(l, mintTestTicket(t, l, p), takeoverTestCredential))
			if err != nil {
				t.Fatalf("admit: %v", err)
			}
			return p, v
		}
		effects := 0
		effect := func() { effects++ }
		released := func(step string) {
			t.Helper()
			if s := l.stats(); s.viewer || s.unitPending || effects != 0 {
				t.Fatalf("%s: %+v effects=%d, want slot and unit released and no native effect", step, s, effects)
			}
		}

		p, v := claim()
		l.endViewer(v)
		_, err := l.grantNativeUnit(v, takeoverTestTarget)
		takeoverRefusedWith(t, err, takeoverClaimRevoked)
		released("revoke before grant")
		l.endPark(p)

		p, v = claim()
		l.endPark(p)
		_, err = l.grantNativeUnit(v, takeoverTestTarget)
		takeoverRefusedWith(t, err, takeoverParkNotCurrent)
		released("park end before grant")

		p, v = claim()
		u, err := l.grantNativeUnit(v, takeoverTestTarget)
		if err != nil {
			t.Fatalf("grant: %v", err)
		}
		l.endViewer(v)
		takeoverRefusedWith(t, l.deliverNativeUnit(u, effect), takeoverClaimRevoked)
		released("revoke before delivery")
		l.endPark(p)

		p, v = claim()
		if u, err = l.grantNativeUnit(v, takeoverTestTarget); err != nil {
			t.Fatalf("grant: %v", err)
		}
		l.endPark(p)
		takeoverRefusedWith(t, l.deliverNativeUnit(u, effect), takeoverParkNotCurrent)
		released("park end before delivery")

		_, v = claim()
		if _, err = l.grantNativeUnit(v, takeoverTarget{"ses-a", "tab-2"}); err == nil {
			t.Fatal("grant for another tab succeeded")
		}
		if u, err = l.grantNativeUnit(v, takeoverTestTarget); err != nil {
			t.Fatalf("grant: %v", err)
		}
		if err := l.deliverNativeUnit(u, effect); err != nil || effects != 1 {
			t.Fatalf("delivery: err=%v effects=%d, want one native effect", err, effects)
		}
		takeoverRefusedWith(t, l.deliverNativeUnit(u, effect), takeoverUnitResolved)
		if effects != 1 {
			t.Fatalf("redelivery ran a second native effect")
		}
	})
}
