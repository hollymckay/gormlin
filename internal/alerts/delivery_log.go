package alerts

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// The alert delivery home: alerts/<YYYY-MM>.jsonl under the data root, append
// only, one line per delivery attempt outcome (written like usage/<YYYY-MM>.jsonl).
// The delivery state of an event on a channel is the last line for the pair;
// the maps in Store are views built from these lines.
const (
	deliveryLogDir = "alerts"
	// Month retention bounds history; stream every selected month to its end.
	maxDeliveryLogMonths = 24
)

type deliveryLine struct {
	EventID   string              `json:"event_id"`
	EventKind seam.AlertEventKind `json:"event_kind"`
	Channel   seam.AlertChannel   `json:"channel"`
	State     string              `json:"state"`
	RemoteID  string              `json:"remote_id,omitempty"`
	// Destination is the exact destination a sending line pins: what a restart
	// needs to re-send the notice with its nonce.
	Destination *seam.DiscordDestination `json:"destination,omitempty"`
	Cause       string                   `json:"cause,omitempty"`
	At          time.Time                `json:"at"`
}

func deliveryLogPath(at time.Time) string {
	return deliveryLogDir + "/" + at.UTC().Format("2006-01") + ".jsonl"
}

// appendDeliveryLine makes one outcome durable. The caller holds s.mu, which
// serializes the writes of this file.
func (s *Store) appendDeliveryLine(line deliveryLine) error {
	path := deliveryLogPath(line.At)
	if err := s.homes.Files.AppendJSONL(path, line); err != nil {
		s.log.Error("alerts delivery line not written", "module", "alerts", "path", path, "event_id", line.EventID,
			"channel", line.Channel, "state", line.State, "decision", "not_written", "effect", "this delivery is missing from the durable delivery log and will not survive a restart", "cause", err.Error())
		return err
	}
	s.log.Info("alerts delivery line written", "module", "alerts", "receipt", true, "path", path, "event_id", line.EventID,
		"event_kind", line.EventKind, "channel", line.Channel, "state", line.State, "remote_id_present", line.RemoteID != "", "cause", line.Cause)
	s.changed()
	return nil
}

// loadDeliveryLog folds every line into the delivery views, once per process,
// oldest first. A Discord event still pending in the log lost its retry with
// the process that ended, so it becomes interrupted, and that is written. One
// whose last line is sending had its create in flight when the process ended:
// it is held for a re-send with the same nonce (see discord_resend.go).
// LoadDeliveryLog folds the delivery log now. The composition calls it when it
// makes the store, so the views an in-app alert list and a Discord pin read are
// complete from the first request; the later prime only needs live events.
func (s *Store) LoadDeliveryLog() { s.loadDeliveryLog() }

func (s *Store) loadDeliveryLog() {
	s.loadOnce.Do(func() {
		names, err := s.homes.Files.List(deliveryLogDir, ".jsonl")
		if err != nil {
			s.log.Error("alerts delivery log unreadable", "module", "alerts", "path", deliveryLogDir, "decision", "skipped", "effect", "past delivery history is not restored", "cause", err.Error())
			return
		}
		if len(names) > maxDeliveryLogMonths {
			s.log.Warn("alerts delivery log: older month files not loaded", "module", "alerts", "files", len(names),
				"loaded", maxDeliveryLogMonths, "bound", maxDeliveryLogMonths, "effect", "older delivery history is not restored")
			names = names[len(names)-maxDeliveryLogMonths:]
		}
		kinds := map[string]seam.AlertEventKind{}
		total, bad := 0, 0
		complete := true
		for _, name := range names {
			if !strings.HasSuffix(name, ".jsonl") {
				continue
			}
			path := deliveryLogDir + "/" + name
			err := s.homes.Files.ReadJSONL(path, func(raw []byte) error {
				var line deliveryLine
				if err := json.Unmarshal(raw, &line); err != nil || line.EventID == "" {
					bad++
					complete = false
					s.log.Debug("alerts delivery line unreadable", "module", "alerts", "path", path, "decision", "skipped")
					return nil
				}
				total++
				kinds[deliveryKey(line.EventID, line.Channel)] = line.EventKind
				s.foldDeliveryLine(line)
				return nil
			})
			if err != nil {
				complete = false
				s.log.Error("alerts delivery month unreadable", "module", "alerts", "path", path, "decision", "stopped_file", "effect", "the rest of this month's delivery history is not restored", "cause", err.Error())
			}
		}
		if bad > 0 {
			s.log.Warn("alerts delivery log: unreadable lines skipped", "module", "alerts", "unreadable", bad, "effect", "those deliveries are absent from restored history", "cause", "malformed JSON or missing event id")
		}
		interrupted, resend := 0, 0
		if complete {
			interrupted = s.interruptPendingDiscord(kinds)
			resend = s.holdSendingDiscordForResend()
		} else {
			s.mu.Lock()
			for _, pin := range s.discord {
				pin.ReplayUncertain = true
			}
			s.mu.Unlock()
			s.log.Error("alerts delivery replay incomplete", "module", "alerts", "effect", "uncertain historical sends are not resumed or reclassified")
		}
		s.log.Info("alerts delivery log loaded", "module", "alerts", "receipt", true, "files", len(names), "lines", total,
			"unreadable", bad, "pending_interrupted", interrupted, "sending_to_resend", resend)
	})
}

func (s *Store) foldDeliveryLine(line deliveryLine) {
	at := line.At.UTC().Format(time.RFC3339Nano)
	s.mu.Lock()
	defer s.mu.Unlock()
	key := deliveryKey(line.EventID, line.Channel)
	d, ok := s.deliveries[key]
	if !ok {
		d = &deliveryState{Created: at}
		s.deliveries[key] = d
	}
	d.State, d.LastError, d.Delivered = line.State, line.Cause, ""
	if line.State == "failed" || line.State == "interrupted" {
		d.Attempts++
	}
	if line.State == "delivered" {
		d.Delivered = at
	}
	if line.Channel == seam.AlertDiscord {
		pin := &discordPin{State: line.State, RemoteID: line.RemoteID, LastError: line.Cause, UpdatedAt: at}
		if line.State == "sending" && line.Destination != nil {
			pin.Destination = *line.Destination
		}
		s.discord[line.EventID] = pin
	}
}

func (s *Store) interruptPendingDiscord(kinds map[string]seam.AlertEventKind) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for key, d := range s.deliveries {
		eventID, channel, _ := strings.Cut(key, "\x00")
		if channel != string(seam.AlertDiscord) || d.State != "pending" {
			continue
		}
		cause := "The Discord notification was still pending when Gormlin stopped and was not retried after the restart."
		if d.LastError != "" {
			cause = d.LastError + " (pending when Gormlin stopped; not retried after the restart)"
		}
		now := time.Now().UTC()
		_ = s.appendDeliveryLine(deliveryLine{EventID: eventID, EventKind: kinds[key], Channel: seam.AlertDiscord, State: "interrupted", Cause: cause, At: now})
		d.State, d.LastError = "interrupted", cause
		d.Attempts++
		if pin, ok := s.discord[eventID]; ok {
			pin.State, pin.LastError, pin.UpdatedAt = "interrupted", cause, now.Format(time.RFC3339Nano)
		}
		n++
	}
	return n
}
