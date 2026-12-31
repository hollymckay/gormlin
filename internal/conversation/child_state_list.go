package conversation

import "sort"

func sortedChildOrigins(st *childState) []childOriginRecord {
	out := make([]childOriginRecord, 0, len(st.origins))
	for _, rec := range st.origins {
		out = append(out, rec)
	}
	sortChildOrigins(out)
	return out
}

func sortChildOrigins(out []childOriginRecord) {
	sort.Slice(out, func(a, b int) bool {
		x, y := out[a].Admission, out[b].Admission
		if !x.CreatedAt.Equal(y.CreatedAt) {
			return x.CreatedAt.Before(y.CreatedAt)
		}
		return x.WorkOriginID < y.WorkOriginID
	})
}
