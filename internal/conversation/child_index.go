package conversation

import (
	"encoding/json"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Project during the jobs scan: loading the books and checking which children
// already settled must not open those same files a second time.
type childIndexRow struct {
	record  childOriginRecord
	dropped int
	settled string
	slim    bool
}

var indexedChild = jobfiles.DeclareIndex(childJobKind, func(job jobfiles.Job) *childIndexRow {
	var rec childOriginRecord
	if json.Unmarshal(job.Body, &rec) != nil || rec.Admission.WorkOriginID == "" {
		return nil
	}
	row := &childIndexRow{dropped: rec.collapseResultRows()}
	row.settled, _ = startSettledBy(job, rec)
	for i, r := range rec.Results {
		if childRunSlimmable(r) {
			row.slim = true
		}
		rec.Results[i] = resultHeader(r)
	}
	for i, p := range rec.PublicationProgress {
		rec.PublicationProgress[i] = p.header()
	}
	if rec.InputKept == nil {
		raw, _ := json.Marshal(rec.Command.Input)
		row.slim = row.slim || len(raw) >= childInputSlimMinSize
	}
	rec.Command.Input = seam.Content{}
	row.record = rec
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
