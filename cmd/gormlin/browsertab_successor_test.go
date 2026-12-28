package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
)

func TestClosedSuccessorErrorFollowsExactSelection(t *testing.T) {
	// Refuse before native dispatch. Both owners name the same keyless tab;
	// only the selection pointer changes while the presentation is pending.
	for _, tc := range []struct {
		name     string
		replaced bool
		want     string
	}{
		{"original owner", false, "The surviving page is open, but its presentation failed. Select its tab to retry."},
		{"replacement owner", true, "new owner's status"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tab := reselectionTestShownTab("survivor", 0)
			b := reselectionTestWiring(tab)
			reselectionTestActive(b, tab, false)
			var logs bytes.Buffer
			b.log = slog.New(slog.NewTextHandler(&logs, nil))
			s := &browserTabRestoreState{activeID: tab.ID, activation: &browserRestoreActivation{target: tab.Key, targetID: tab.ID, claimed: true}}
			tab.selection = s
			s.nativeGuard = func() error {
				if tc.replaced {
					b.mu.Lock()
					tab.selection = &browserTabRestoreState{activeID: tab.ID}
					b.stateError = "new owner's status"
					b.mu.Unlock()
				}
				return errors.New("presentation refused")
			}
			b.presentClosedSuccessor(context.Background(), s, "test")
			if b.stateError != tc.want {
				t.Fatalf("stateError = %q, want %q", b.stateError, tc.want)
			}
			if strings.Contains(logs.String(), "survivor_not_shown_no_native_close_replay") == tc.replaced ||
				strings.Contains(logs.String(), "successor_selection_not_current") != tc.replaced {
				t.Fatalf("wrong presentation receipt: %s", logs.String())
			}
		})
	}
}
