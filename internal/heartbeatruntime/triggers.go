package heartbeatruntime

import (
	"context"
	"slices"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// The join between the MCP client and the heartbeat store (design: sts2-bare
// docs/DESIGN-gormlin-wake.md). Two directions:
//
//   - wants: the store's enabled trigger schedules name (server, uri) pairs;
//     the MCP client is told that set whenever the store changes, and again
//     on a backoff while a want is not listening for a reason a retry can fix
//     (a game restart ends the listen while Gormlin's HTTP session lives on).
//   - notices: the MCP client's one port calls ResourceUpdated; it asks the
//     store to Fire, with "busy" read from the agent activity authority.
//
// Nothing here makes a wake: Fire only sets a due time, and the scheduler
// that already claims clock schedules does the rest.

const (
	triggerRetryFirst = 5 * time.Second
	triggerRetryMax   = time.Minute
	triggerCallLimit  = 2 * time.Second
)

// retryable is a not-listening cause a fresh subscribe can fix.
func retryable(st seam.MCPResourceSubscriptionState) bool {
	if st.State == seam.MCPSubscriptionListening || st.State == seam.MCPSubscriptionRequested {
		return false
	}
	switch st.Cause {
	case seam.MCPSubscriptionCauseListenEnded, seam.MCPSubscriptionCauseNoAcknowledge:
		return true
	}
	return len(st.Cause) > len("listen_refused") && st.Cause[:len("listen_refused")] == "listen_refused"
}

// triggerLoop keeps the MCP client's wanted set and the browser's watched-tab
// set equal to the store's, and re-asks the MCP client on a backoff while a
// want could recover by itself.
func (s *Service) triggerLoop() {
	if s.ResourceWants == nil && s.TabWants == nil {
		return
	}
	changes := s.Store.Subscribe()
	defer changes.Close()
	var sent []seam.MCPResourceWant
	var sentTabs []seam.BrowserTabWant
	sentOnce := false
	backoff := triggerRetryFirst
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-s.Lifetime.Done():
			return
		case <-changes.C():
		case <-timer.C:
		}
		ctx, cancel := context.WithTimeout(s.Lifetime, triggerCallLimit)
		wants, err := s.Store.TriggerWants(ctx, s.Endpoint.PrincipalID)
		var tabs []seam.BrowserTabWant
		var tabErr error
		if s.TabWants != nil {
			tabs, tabErr = s.Store.TriggerTabWants(ctx, s.Endpoint.PrincipalID)
		}
		cancel()
		if err != nil || tabErr != nil {
			cause := err
			if cause == nil {
				cause = tabErr
			}
			s.Logger.Warn("heartbeat.trigger_wants_failed", "module", "heartbeat", "cause", cause.Error(),
				"effect", "the MCP client and the browser keep their last wanted sets; read again on retry")
			timer.Reset(backoff)
			backoff = min(backoff*2, triggerRetryMax)
			continue
		}
		stale := s.staleWants(wants)
		if s.ResourceWants != nil && (!sentOnce || !slices.Equal(wants, sent) || len(stale) > 0) {
			s.ResourceWants(wants)
			reason := "store_changed"
			if len(stale) > 0 && sentOnce && slices.Equal(wants, sent) {
				reason = "retry_not_listening"
			}
			s.Logger.Info("heartbeat.trigger_wants_sent", "module", "heartbeat", "receipt", true,
				"wants", len(wants), "reason", reason, "retrying", len(stale), "next_retry_ms", backoff.Milliseconds())
			sent = slices.Clone(wants)
		}
		if s.TabWants != nil && (!sentOnce || !slices.Equal(tabs, sentTabs)) {
			s.TabWants(tabs)
			s.Logger.Info("heartbeat.trigger_tab_wants_sent", "module", "heartbeat", "receipt", true,
				"watched_tabs", len(tabs), "reason", "store_changed")
			sentTabs = slices.Clone(tabs)
		}
		sentOnce = true
		if len(stale) > 0 {
			timer.Reset(backoff)
			backoff = min(backoff*2, triggerRetryMax)
		} else {
			backoff = triggerRetryFirst
		}
	}
}

// staleWants are the wants the MCP client reports not listening for a cause a
// retry can fix. Without a Subscriptions reader nothing is retried.
func (s *Service) staleWants(wants []seam.MCPResourceWant) []seam.MCPResourceWant {
	if s.Subscriptions == nil {
		return nil
	}
	var out []seam.MCPResourceWant
	for _, w := range wants {
		if st, ok := s.Subscriptions(w.Server, w.URI); ok && retryable(st) {
			out = append(out, w)
		}
	}
	return out
}

// ResourceUpdated is the heartbeat side of the MCP client's one port. It is
// called on the client's own hand-off goroutine, never the SDK's.
func (s *Service) ResourceUpdated(update seam.MCPResourceUpdate) {
	if s == nil || s.Lifetime.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(s.Lifetime, triggerCallLimit)
	defer cancel()
	result, err := s.Store.Fire(ctx, s.Endpoint.PrincipalID, update, func(dest seam.ConversationCoordinate) (bool, string) {
		return s.conversationBusy(ctx, dest)
	})
	if err != nil {
		s.Logger.Warn("heartbeat.trigger_notice_failed", "module", "heartbeat", "server", update.Server,
			"generation", update.Generation, "cause", err.Error(), "effect", "this notice made nothing due")
		return
	}
	s.Logger.Debug("heartbeat.trigger_notice", "module", "heartbeat", "server", update.Server,
		"generation", update.Generation, "matched", result.Matched, "observed_at", update.ObservedAt)
}

// TabChanged is the browser side's notice for a browser_tab trigger: the text
// of the element matching selector changed in the tab whose page URL is uri.
// It sets the matching browser_tab schedules due through Fire (same URL and
// selector), the same way ResourceUpdated does for an MCP resource. The notice
// carries no content.
func (s *Service) TabChanged(uri, selector string) {
	if s == nil || s.Lifetime.Err() != nil || uri == "" || selector == "" {
		return
	}
	ctx, cancel := context.WithTimeout(s.Lifetime, triggerCallLimit)
	defer cancel()
	update := seam.MCPResourceUpdate{Kind: seam.HeartbeatTriggerBrowserTab, URI: uri, Selector: selector, ObservedAt: time.Now().UTC()}
	result, err := s.Store.Fire(ctx, s.Endpoint.PrincipalID, update, func(dest seam.ConversationCoordinate) (bool, string) {
		return s.conversationBusy(ctx, dest)
	})
	if err != nil {
		s.Logger.Warn("heartbeat.tab_notice_failed", "module", "heartbeat", "cause", err.Error(), "effect", "this notice made nothing due")
		return
	}
	s.Logger.Info("heartbeat.tab_notice", "module", "heartbeat", "receipt", true, "matched", result.Matched, "observed_at", update.ObservedAt)
}

// conversationBusy reads the activity authority. A read that cannot prove the
// conversation idle counts as busy: a drop schedule must not spend a turn on
// a guess.
func (s *Service) conversationBusy(ctx context.Context, dest seam.ConversationCoordinate) (bool, string) {
	if s.Activity == nil {
		return true, "activity_unavailable"
	}
	if main, err := s.currentMain(ctx, dest.StandingAgentID); err == nil {
		dest = main // the saved conversation is not where this schedule's runs go
	}
	snap, err := s.Activity.ReadActiveWork(ctx, dest.StandingAgentID, dest.ConversationID)
	switch {
	case err != nil:
		s.Logger.Debug("heartbeat.trigger_busy_read_failed", "module", "heartbeat", "conversation_id", dest.ConversationID, "cause", err.Error())
		return true, "activity_unavailable"
	case !snap.Available || snap.Closing:
		return true, "activity_unavailable"
	case len(snap.Operations) > 0:
		return true, "turn_" + string(snap.Operations[0].State)
	}
	return false, ""
}
