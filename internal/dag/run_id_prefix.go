package dag

import (
	"strings"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// runIDPrefixMin is the shortest run id prefix the screens show and a caller
// may carry back into a tool call: the id's first 8 hex characters.
const runIDPrefixMin = 8

// resolveRunPrefix takes the id a caller named and returns the run id to use.
// A full id is returned unchanged. An id of at least runIDPrefixMin characters
// that names no run is matched against the run list the caller's read already
// loaded, so the screens' 8-character ids work; no index or record is kept.
// Exactly one match is used, several are refused, and none is returned
// unchanged so the missing-run answer stays what it was.
func (s *Store) resolveRunPrefix(all []*runDoc, id seam.OpaqueID) (seam.OpaqueID, error) {
	if len(id) < runIDPrefixMin {
		return id, nil
	}
	var match seam.OpaqueID
	matches := 0
	for _, r := range all {
		if strings.HasPrefix(string(r.RunID), string(id)) {
			match, matches = r.RunID, matches+1
		}
	}
	switch {
	case matches == 1:
		if match != id {
			s.log.Info("DAG run id resolved from its prefix", "module", "dag", "receipt", true,
				"run_id_prefix", string(id), "run_id", string(match), "effect", "the run the screen names by its first 8 characters is used")
		}
		return match, nil
	case matches > 1:
		s.log.Info("DAG run id prefix is ambiguous", "module", "dag", "receipt", true,
			"run_id_prefix", string(id), "matches", matches, "effect", "the caller is asked for the full id")
		return id, invalid("run_ambiguous", "Several runs start with "+string(id)+"; give the full id.")
	}
	return id, nil
}
