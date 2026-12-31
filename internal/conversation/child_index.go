package conversation

import (
	"encoding/json"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Only explicit slimming needs this projection. A general jobs listing must
// not make the whole historical assignment book resident again.
type childIndexRow struct {
	origin seam.OpaqueID
	slim   bool
}

var indexedChild = jobfiles.DeclareIndex(childJobKind, func(job jobfiles.Job) *childIndexRow {
	var rec childOriginRecord
	if json.Unmarshal(job.Body, &rec) != nil || rec.Admission.WorkOriginID == "" {
		return nil
	}
	rec.collapseResultRows()
	row := &childIndexRow{origin: rec.Admission.WorkOriginID}
	for _, r := range rec.Results {
		if childRunSlimmable(r) {
			row.slim = true
			break
		}
	}
	if rec.InputKept == nil {
		raw, _ := json.Marshal(rec.Command.Input)
		row.slim = row.slim || len(raw) >= childInputSlimMinSize
	}
	return row
})

func (rec childOriginRecord) originHeader() childOriginRecord {
	rec.Command.Input = seam.Content{}
	rec.Results, rec.Publications, rec.PublicationProgress, rec.Quiet = nil, nil, nil, nil
	return rec
}

func resultHeader(obs seam.ChildResultObservation) seam.ChildResultObservation {
	obs.Response, obs.FinalAssistantContent, obs.ResponseKept, obs.FinalAssistantReport = nil, nil, nil, nil
	if e := obs.Error; e != nil {
		obs.Error = &seam.TypedError{Code: e.Code, UnderlyingCause: seam.UnderlyingCause{Type: e.UnderlyingCause.Type}}
	}
	return obs
}

func (p childPublicationProgress) header() childPublicationProgress {
	p.Command = seam.WakeCreateCommand{ParentWorkOriginID: p.Command.ParentWorkOriginID}
	return p
}
