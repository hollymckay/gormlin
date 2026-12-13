package palacecontext

import (
	"encoding/json"
	"errors"
	"strconv"

	"github.com/jeffpierce/gormlin/internal/palace"
	"github.com/jeffpierce/gormlin/internal/seam"
)

type contextEnvelope struct {
	UntrustedData   bool                          `json:"untrusted_data"`
	ConfigRevision  seam.ConfigRevision           `json:"-"`
	Database        string                        `json:"database,omitempty"`
	BootstrapStatus string                        `json:"bootstrap_status,omitempty"`
	WhiffStatus     string                        `json:"whiff_status,omitempty"`
	BootstrapCause  string                        `json:"bootstrap_cause,omitempty"`
	PersonalStatus  string                        `json:"personal_database_status,omitempty"`
	PersonalCause   string                        `json:"personal_database_cause,omitempty"`
	WhiffCause      string                        `json:"whiff_cause,omitempty"`
	BootstrapMS     int64                         `json:"-"`
	WhiffMS         int64                         `json:"-"`
	Bootstrap       *seam.PalaceBootstrapResponse `json:"bootstrap,omitempty"`
	Whiffs          modelWhiffHits                `json:"whiffs,omitempty"`
	// PreviousTurnWhiffs are hits only the previous turn's query found
	// (previous_turn_envelope.go): their own share and byte budget, below
	// Whiffs, and the first records dropped for size.
	PreviousTurnWhiffs modelWhiffHits `json:"previous_turn_whiffs,omitempty"`
	// PreviousTurnWhiffStatus and PreviousTurnWhiffCause say the previous
	// turn's query failed ("degraded"/"unavailable"); like its hits they get
	// only the room the own envelope leaves (addPreviousTurnStatus).
	PreviousTurnWhiffStatus string `json:"previous_turn_whiff_status,omitempty"`
	PreviousTurnWhiffCause  string `json:"previous_turn_whiff_cause,omitempty"`
	WhiffsTruncated         bool   `json:"whiffs_truncated,omitempty"`
	OmittedCount            int    `json:"omitted_count"`
	// cuts names every record boundedJSON left out to fit the bound, in the
	// order it dropped them (envelope_cuts.go logs them).
	cuts []string
	// previousCuts names the previous-turn whiffs over their own byte budget
	// (capPreviousTurnWhiffs); they are never refilled.
	previousCuts []string
	// deduped names the bootstrap stubs one role repeated from another and
	// were sent once (bootstrap_dedupe.go).
	deduped []string
	// notes and noticesCut let settleRoles write role notices that match
	// the records sent (envelope_notices.go).
	notes      *bootstrapNotes
	noticesCut []string
	// limit is this turn's bound (seam.PalaceTurnContextLimit); 0 = 16 KiB.
	limit int
}

func (data contextEnvelope) bound() int {
	if data.limit > 0 {
		return data.limit
	}
	return maxContextJSONBytes
}

// modelWhiffHits preserves admission order for bounding and habituation. Only
// the rendered copy is arm-ordered, and diagnostic scores never reach a model.
type modelWhiffHits []palace.WhiffRenderedHit

func (hits modelWhiffHits) MarshalJSON() ([]byte, error) {
	type hit struct {
		Database      string
		MemoryID      int64
		Subject       string
		Snippet       string
		Arm           palace.WhiffArm
		MatchedFields []string
		MatchedVia    string `json:",omitempty"`
	}
	ordered := palace.OrderWhiffHits(hits)
	out := make([]hit, 0, len(ordered))
	for _, item := range ordered {
		out = append(out, hit{Database: item.Database, MemoryID: item.MemoryID, Subject: item.Subject,
			Snippet: item.Snippet, Arm: item.Arm, MatchedFields: item.MatchedFields, MatchedVia: item.MatchedVia})
	}
	return json.Marshal(out)
}

func cloneHits(hits []palace.WhiffRenderedHit) []palace.WhiffRenderedHit {
	out := append([]palace.WhiffRenderedHit(nil), hits...)
	for i := range out {
		out[i].MatchedFields = append([]string(nil), hits[i].MatchedFields...)
	}
	return out
}

// boundedJSON drops complete records only. The bound (16 KiB, 26 KiB on a
// session's first turn) is on the whole UTF-8 JSON value; bodies, subjects
// and provenance are never sliced.
// Once it fits, every dropped record that still fits goes back (refill).
// The message's own envelope is packed first without previous_turn_whiffs
// or the previous query's status, which then get only the room it left
// (addPreviousTurnStatus, addPreviousTurnWhiffs): w2ctx2 review D1 saw an
// uncut previous-turn whiff's count in omitted_count keep an own whiff from
// fitting back by one byte.
func boundedJSON(data contextEnvelope) (string, contextEnvelope, error) {
	data = cloneEnvelope(data)
	capPreviousTurnWhiffs(&data)
	previous, status, cause := data.PreviousTurnWhiffs, data.PreviousTurnWhiffStatus, data.PreviousTurnWhiffCause
	data.PreviousTurnWhiffs, data.PreviousTurnWhiffStatus, data.PreviousTurnWhiffCause = nil, "", ""
	text, data, err := boundedOwnJSON(data)
	if err != nil {
		return "", data, err
	}
	if text, data, err = addPreviousTurnStatus(text, data, status, cause); err != nil {
		return "", data, err
	}
	return addPreviousTurnWhiffs(text, data, previous)
}

// boundedOwnJSON drops and refills the message's own records.
func boundedOwnJSON(data contextEnvelope) (string, contextEnvelope, error) {
	truncatedIn := data.WhiffsTruncated
	var dropped []envelopeCut
	for {
		raw, err := marshalEnvelope(&data)
		if err != nil {
			return "", data, err
		}
		if len(raw) <= data.bound() {
			return refill(string(raw), data, dropped, truncatedIn)
		}
		cut := dropOne(&data)
		if cut.name == "" {
			return "", data, errors.New("automatic Palace context metadata exceeds its bound")
		}
		dropped = append(dropped, cut)
		data.cuts = append(data.cuts, cut.name)
		if !cut.notice {
			data.OmittedCount++ // a notice is not a record
		}
	}
}

func cloneEnvelope(in contextEnvelope) contextEnvelope {
	out := in
	out.Whiffs = cloneHits(in.Whiffs)
	out.PreviousTurnWhiffs = cloneHits(in.PreviousTurnWhiffs)
	out.cuts = append([]string(nil), in.cuts...)
	out.previousCuts = append([]string(nil), in.previousCuts...)
	out.noticesCut = append([]string(nil), in.noticesCut...)
	if in.Bootstrap != nil {
		copy := *in.Bootstrap
		copy.Roles = append([]seam.PalaceBootstrapRoleStatus(nil), in.Bootstrap.Roles...)
		copy.Recent = append([]seam.PalaceBootstrapStub(nil), in.Bootstrap.Recent...)
		copy.Sessions = append([]seam.PalaceBootstrapStub(nil), in.Bootstrap.Sessions...)
		copy.Project = append([]seam.PalaceBootstrapStub(nil), in.Bootstrap.Project...)
		copy.Shared = append([]seam.PalaceBootstrapStub(nil), in.Bootstrap.Shared...)
		copy.About = append([]seam.PalaceBootstrapStub(nil), in.Bootstrap.About...)
		if in.Bootstrap.Handoff != nil {
			handoff := *in.Bootstrap.Handoff
			copy.Handoff = &handoff
		}
		if in.Bootstrap.PreviousHandoff != nil {
			previous := *in.Bootstrap.PreviousHandoff
			copy.PreviousHandoff = &previous
		}
		out.Bootstrap = &copy
	}
	return out
}

// dropOne removes the least important record and names it. Whiffs go first,
// lowest-admitted first: a session's orientation (stubs, then the previous
// handoff, then the handoff itself) never loses to a whiff (w2rank_review2 R1:
// twelve whiffs pushed the prime handoff and all six stubs out of a bootstrap
// turn). A role's "listed under" notice goes right after its own stubs: that
// is where its copies of those stubs would have gone without the dedupe, so a
// deduped stub is cut no sooner than it would have been (w2fix review a2 D3).
// It returns a cut with no name when nothing is left to drop.
func dropOne(data *contextEnvelope) envelopeCut {
	if n := len(data.Whiffs); n > 0 {
		last := data.Whiffs[n-1]
		data.Whiffs = data.Whiffs[:n-1]
		data.WhiffsTruncated = true
		return envelopeCut{name: cutWhiff + ":" + last.Database + ":" + strconv.FormatInt(last.MemoryID, 10), whiff: &last}
	}
	boot := data.Bootstrap
	if boot == nil {
		return envelopeCut{}
	}
	for _, arm := range stubDropOrder {
		rows, database := stubArm(boot, arm)
		if n := len(*rows); n > 0 {
			stub := (*rows)[n-1]
			*rows = (*rows)[:n-1]
			return envelopeCut{name: arm + ":" + database + ":" + strconv.FormatInt(stub.ID, 10), arm: arm, stub: &stub}
		}
		if noticeLive(data, arm) {
			data.noticesCut = append(data.noticesCut, arm)
			return envelopeCut{name: cutDedupeNotice + ":" + database + ":" + arm, arm: arm, notice: true}
		}
	}
	if previous := boot.PreviousHandoff; previous != nil {
		boot.PreviousHandoff = nil
		return envelopeCut{name: cutPreviousHandoff + ":" + boot.Scope.Handoff + ":" + strconv.FormatInt(previous.ID, 10), previous: previous}
	}
	if handoff := boot.Handoff; handoff != nil {
		boot.Handoff = nil
		return envelopeCut{name: cutHandoff + ":" + boot.Scope.Handoff + ":" + strconv.FormatInt(handoff.ID, 10), handoff: handoff}
	}
	return envelopeCut{}
}
