// ported from the earlier implementation (nodesSummary, truncateStr)
// ported 2026-09-21
// seam adaptation: nodesSummary and truncateStr are split into their own
// file for the 300-line file limit and renamed graphContextNodeSummary /
// truncateGraphContextStr, scoped to this contract, so they cannot collide
// with a same-named helper another leaf declares. nodesSummary's outEdges/
// inEdges map lookups become View.OutEdges/InEdges reads, which here count
// every class except similarity: a citation row is a real connection and
// appears in the node's count and type list exactly like a semantic claim
// does, while similarity rows are projected from vectors rather than written
// by anyone, so counting them would only restate embedding hubness [bug:725].
// divergences: none beyond the type-seam adaptation above; the "{subject} |
// N connections | avg {strength:.2f} | >type,<type" format ports unchanged.
package palace

import (
	"fmt"
	"slices"
)

// graphContextNodeSummary creates a summary string for a graph node.
// Format: "{subject} | N connections | avg {strength:.2f} | >type,<type"
func graphContextNodeSummary(view View, mem Memory) string {
	subj := mem.Subject
	if subj == "" {
		subj = truncateGraphContextStr(mem.Content, 40)
	}

	outTypes := make(map[string]bool)
	inTypes := make(map[string]bool)
	var totalStrength float64
	connectionCount := 0

	for _, e := range view.OutEdges(mem.ID) {
		if e.Class == EdgeClassSimilarity {
			continue
		}
		outTypes[e.RelationType] = true
		totalStrength += e.Strength
		connectionCount++
	}
	for _, e := range view.InEdges(mem.ID) {
		if e.Class == EdgeClassSimilarity {
			continue
		}
		inTypes[e.RelationType] = true
		totalStrength += e.Strength
		connectionCount++
	}

	avgStrength := 0.0
	if connectionCount > 0 {
		avgStrength = totalStrength / float64(connectionCount)
	}

	allTypes := make(map[string]bool)
	for t := range outTypes {
		allTypes[t] = true
	}
	for t := range inTypes {
		allTypes[t] = true
	}

	typeStr := ""
	types := make([]string, 0, len(allTypes))
	for t := range allTypes {
		types = append(types, t)
	}
	slices.Sort(types)
	for _, t := range types {
		if typeStr != "" {
			typeStr += ","
		}
		isOut, isIn := outTypes[t], inTypes[t]
		switch {
		case isOut && isIn:
			typeStr += "<>" + t
		case isOut:
			typeStr += ">" + t
		default:
			typeStr += "<" + t
		}
	}

	return fmt.Sprintf("%s | %d connections | avg %.2f | %s", subj, connectionCount, avgStrength, typeStr)
}

// truncateGraphContextStr applies a byte bound without splitting a UTF-8 rune.
// It appends "..." when truncated if the bound leaves room for the marker.
func truncateGraphContextStr(s string, maxLen int) string {
	if maxLen <= 0 {
		return ""
	}
	if len(s) <= maxLen {
		return s
	}
	if maxLen <= 3 {
		return utf8SafeCut(s, maxLen)
	}
	return utf8SafeCut(s, maxLen-3) + "..."
}
