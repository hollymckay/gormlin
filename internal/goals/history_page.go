package goals

import (
	"encoding/json"
	"fmt"
	"unicode/utf8"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func historyPageReply(base seam.GoalReadReply, records []seam.GoalHistoryRecord, cursor goalHistoryCursor, complete bool) seam.GoalReadReply {
	if records == nil {
		records = []seam.GoalHistoryRecord{}
	}
	page := *base.History
	page.Records, page.Complete, page.NextCursor = records, complete, ""
	if !complete {
		page.NextCursor = encodeHistoryCursor(cursor)
	}
	base.History = &page
	return base
}

func historyReplyFits(reply seam.GoalReadReply, maxBytes int) bool {
	raw, err := json.Marshal(reply)
	return err == nil && len(raw) <= maxBytes
}

func buildHistoryPage(g *goal, base seam.GoalReadReply,
	cursor goalHistoryCursor, limit, maxBytes int) (seam.GoalReadReply, error) {
	var records []seam.GoalHistoryRecord
	for len(records) < limit {
		position, source, pos, err := seekHistoryRow(g, cursor)
		if err != nil {
			return base, err
		}
		if pos == 0 {
			return historyPageReply(base, records, position, true), nil
		}
		row, err := readHistoryRow(g, source, pos)
		if err != nil {
			return base, err
		}
		cursor = position
		record := row.record
		offset := cursor.Offset
		if cursor.FragmentRow != 0 && cursor.RecordDigest != record.SHA256 {
			// The caller must discard earlier fragments of the old digest.
			// Return the new version from offset zero rather than mixing values.
			offset, record.RecordChanged = 0, true
		}
		if offset > len(record.JSON) {
			return base, fmt.Errorf("goals: history fragment offset exceeds its record; restart this section without a cursor")
		}
		after := cursor
		after.Before, after.FragmentRow, after.Offset, after.RecordDigest = row.rowID, 0, 0, ""
		after, _, next, err := seekHistoryRow(g, after)
		if err != nil {
			return base, err
		}
		if cursor.FragmentRow == 0 && record.TotalBytes <= maxBytes {
			candidate := historyPageReply(base, append(records, record), after, next == 0)
			if historyReplyFits(candidate, maxBytes) {
				records, cursor = candidate.History.Records, after
				if next == 0 {
					return candidate, nil
				}
				continue
			}
		}
		if len(records) > 0 {
			return historyPageReply(base, records, cursor, false), nil
		}
		return fragmentHistoryRecord(base, cursor, after, row, record, offset, next == 0, maxBytes)
	}
	return historyPageReply(base, records, cursor, false), nil
}

func fragmentHistoryRecord(base seam.GoalReadReply, cursor, after goalHistoryCursor,
	row *goalHistoryRow, record seam.GoalHistoryRecord, offset int, last bool, maxBytes int) (seam.GoalReadReply, error) {
	raw := record.JSON
	if !utf8.Valid(raw) || offset < 0 || offset >= len(raw) || !utf8.RuneStart(raw[offset]) {
		return base, fmt.Errorf("goals: history fragment is not at a valid UTF-8 record position; restart this section without a cursor")
	}
	build := func(end int) seam.GoalReadReply {
		item, next := record, cursor
		item.JSON = nil
		item.Fragment = &seam.GoalHistoryFragment{OffsetBytes: offset, Text: string(raw[offset:end]), ReturnedBytes: end - offset, NextOffset: end, Complete: end == len(raw)}
		complete := last && end == len(raw)
		if end == len(raw) {
			next = after
		} else {
			next.FragmentRow, next.Offset, next.RecordDigest = row.rowID, end, record.SHA256
		}
		return historyPageReply(base, []seam.GoalHistoryRecord{item}, next, complete)
	}
	if len(raw)-offset <= maxBytes && historyReplyFits(build(len(raw)), maxBytes) {
		return build(len(raw)), nil
	}
	low, high, best := offset+1, min(len(raw), offset+maxBytes), offset
	for low <= high {
		middle := low + (high-low)/2
		cut := middle
		for cut > offset && cut < len(raw) && !utf8.RuneStart(raw[cut]) {
			cut--
		}
		if cut > offset && historyReplyFits(build(cut), maxBytes) {
			best, low = cut, middle+1
		} else {
			high = middle - 1
		}
	}
	if best == offset {
		return base, fmt.Errorf("goals: history.max_bytes is too small for record/cursor metadata; use %d", seam.GoalHistoryDefaultBytes)
	}
	return build(best), nil
}
