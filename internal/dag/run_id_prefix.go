package dag

import (
	"strings"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// runIDPrefixMin is the length of the run id prefix the screens show.
const runIDPrefixMin = 8

// resolveRunPrefix returns the run id to use for the id a caller named. An id of
// at least runIDPrefixMin characters that names no run is matched against the
// loaded run list: one match is used, several are refused, none is returned
// unchanged so the missing-run answer stays what it was.
func resolveRunPrefix(all []*runRow, id seam.OpaqueID) (seam.OpaqueID, error) {
	if len(id) < runIDPrefixMin {
		return id, nil
	}
	var match seam.OpaqueID
	matches := 0
	for _, r := range all {
		if r.RunID == id {
			return id, nil
		}
		if strings.HasPrefix(string(r.RunID), string(id)) {
			match, matches = r.RunID, matches+1
		}
	}
	if matches > 1 {
		return id, invalid("run_ambiguous", "Several runs start with "+string(id)+"; give the full id.")
	}
	if matches == 1 {
		return match, nil
	}
	return id, nil
}
