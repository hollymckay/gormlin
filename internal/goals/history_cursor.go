package goals

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type goalHistoryCursor struct {
	Version      int                     `json:"version"`
	Principal    seam.OpaqueID           `json:"principal"`
	Standing     seam.OpaqueID           `json:"standing"`
	Goal         seam.OpaqueID           `json:"goal"`
	Section      seam.GoalHistorySection `json:"section"`
	Watermarks   []int64                 `json:"watermarks"`
	Source       int                     `json:"source"`
	Before       int64                   `json:"before,omitempty"`
	FragmentRow  int64                   `json:"fragment_row,omitempty"`
	Offset       int                     `json:"offset,omitempty"`
	RecordDigest string                  `json:"record_digest,omitempty"`
}

func historyDigest(raw []byte) string {
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}

func encodeHistoryCursor(cursor goalHistoryCursor) string {
	raw, _ := json.Marshal(cursor)
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeHistoryCursor(raw string, q seam.GoalReadQuery, standing seam.OpaqueID) (goalHistoryCursor, error) {
	var cursor goalHistoryCursor
	decoded, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || json.Unmarshal(decoded, &cursor) != nil || cursor.Version != 1 {
		return cursor, fmt.Errorf("goals: history cursor is not a supported history cursor; use history.next_cursor, not the goal-list cursor")
	}
	if cursor.Standing != standing || cursor.Goal != q.GoalID {
		return cursor, fmt.Errorf("goals: history cursor belongs to a different goal or caller scope; start this goal without a history cursor")
	}
	if q.History.Section != "" && cursor.Section != q.History.Section {
		return cursor, fmt.Errorf("goals: history cursor belongs to section %s; repeat that section or start a new section without a cursor", cursor.Section)
	}
	sources, err := historySources(cursor.Section)
	if err != nil {
		return cursor, err
	}
	if len(cursor.Watermarks) != len(sources) || cursor.Source < 0 || cursor.Source >= len(sources) || cursor.Before < 0 || cursor.FragmentRow < 0 || cursor.Offset < 0 {
		return cursor, fmt.Errorf("goals: history cursor position is invalid; restart the section without a cursor")
	}
	for _, mark := range cursor.Watermarks {
		if mark < 0 {
			return cursor, fmt.Errorf("goals: history cursor watermark is invalid; restart the section without a cursor")
		}
	}
	if cursor.Before > cursor.Watermarks[cursor.Source] || cursor.FragmentRow > cursor.Watermarks[cursor.Source] ||
		(cursor.FragmentRow == 0 && (cursor.Offset != 0 || cursor.RecordDigest != "")) {
		return cursor, fmt.Errorf("goals: history cursor record position does not match its source watermark; restart the section without a cursor")
	}
	if cursor.FragmentRow > 0 && (cursor.RecordDigest == "" || cursor.Offset == 0) {
		return cursor, fmt.Errorf("goals: history fragment cursor lacks its record digest or offset; use the returned history.next_cursor")
	}
	return cursor, nil
}

func newHistoryCursor(g *goal, q seam.GoalReadQuery, standing seam.OpaqueID) (goalHistoryCursor, error) {
	section := q.History.Section
	if section == "" {
		section = seam.GoalHistoryAll
	}
	sources, err := historySources(section)
	if err != nil {
		return goalHistoryCursor{}, err
	}
	cursor := goalHistoryCursor{Version: 1, Principal: q.PrincipalID, Standing: standing,
		Goal: q.GoalID, Section: section, Watermarks: make([]int64, len(sources))}
	for i, source := range sources {
		cursor.Watermarks[i] = historyWatermark(g, source)
	}
	return cursor, nil
}

// Looking ahead to the next record must not materialize its requests.
func seekHistoryRow(g *goal, cursor goalHistoryCursor) (goalHistoryCursor, goalHistorySource, int64, error) {
	sources, _ := historySources(cursor.Section)
	for cursor.Source < len(sources) {
		src := sources[cursor.Source]
		pos := historyPositionFor(g, src, cursor.Watermarks[cursor.Source], cursor.Before, cursor.FragmentRow)
		if pos > 0 {
			return cursor, src, pos, nil
		}
		if cursor.FragmentRow != 0 {
			return cursor, src, 0, fmt.Errorf("goals: the fragmented history record is no longer available; restart this section without a cursor")
		}
		cursor.Source++
		cursor.Before = 0
	}
	return cursor, goalHistorySource{}, 0, nil
}
