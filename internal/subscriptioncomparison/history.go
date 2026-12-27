package subscriptioncomparison

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type historyCursor struct {
	AccountID  seam.OpaqueID `json:"a"`
	VendorID   string        `json:"v"`
	StartNS    int64         `json:"s"`
	EndNS      int64         `json:"e"`
	RecordedNS int64         `json:"r"`
	EvidenceID seam.OpaqueID `json:"i"`
}

func (s *Store) ReadChargeHistory(ctx context.Context, request seam.SubscriptionChargeHistoryRequest) (seam.SubscriptionChargeHistoryReply, error) {
	if err := s.ready(); err != nil {
		return seam.SubscriptionChargeHistoryReply{}, err
	}
	if !validScope(request.SubscriptionPeriodScope) || request.Limit < 1 || request.Limit > 100 || len(request.Cursor) > 2048 {
		return seam.SubscriptionChargeHistoryReply{}, errors.New("subscription comparison: invalid charge history scope or page size")
	}
	var cursor *historyCursor
	if request.Cursor != "" {
		decoded, err := decodeCursor(request.Cursor)
		if err != nil || decoded.AccountID != request.AccountID || decoded.VendorID != request.VendorID ||
			decoded.StartNS != request.PeriodStart.UnixNano() || decoded.EndNS != request.PeriodEnd.UnixNano() || decoded.EvidenceID == "" {
			return seam.SubscriptionChargeHistoryReply{}, errors.New("subscription comparison: history cursor is invalid for the requested scope")
		}
		cursor = &decoded
	}
	out := seam.SubscriptionChargeHistoryReply{SubscriptionPeriodScope: request.SubscriptionPeriodScope,
		Evidence: make([]seam.SubscriptionChargeEvidence, 0, request.Limit)}
	s.mu.Lock()
	if err := s.loadLocked(); err != nil {
		s.mu.Unlock()
		return seam.SubscriptionChargeHistoryReply{}, err
	}
	scoped := make([]seam.SubscriptionChargeEvidence, 0)
	for _, e := range s.evidence {
		if sameScope(e, request.SubscriptionPeriodScope) {
			scoped = append(scoped, e)
		}
	}
	s.mu.Unlock()
	sort.Slice(scoped, func(i, j int) bool {
		if !scoped[i].RecordedAt.Equal(scoped[j].RecordedAt) {
			return scoped[i].RecordedAt.After(scoped[j].RecordedAt)
		}
		return scoped[i].EvidenceID > scoped[j].EvidenceID
	})
	var err error
	for _, item := range scoped {
		if cursor != nil && !(item.RecordedAt.UnixNano() < cursor.RecordedNS ||
			(item.RecordedAt.UnixNano() == cursor.RecordedNS && item.EvidenceID < cursor.EvidenceID)) {
			continue
		}
		if len(out.Evidence) == request.Limit {
			last := out.Evidence[len(out.Evidence)-1]
			out.NextCursor, err = encodeCursor(historyCursor{AccountID: request.AccountID, VendorID: request.VendorID,
				StartNS: request.PeriodStart.UnixNano(), EndNS: request.PeriodEnd.UnixNano(),
				RecordedNS: last.RecordedAt.UnixNano(), EvidenceID: last.EvidenceID})
			break
		}
		out.Evidence = append(out.Evidence, item)
	}
	return out, err
}

func encodeCursor(cursor historyCursor) (string, error) {
	raw, err := json.Marshal(cursor)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func decodeCursor(value string) (historyCursor, error) {
	var cursor historyCursor
	raw, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return cursor, err
	}
	if len(raw) > 1024 {
		return cursor, fmt.Errorf("cursor too large")
	}
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&cursor); err != nil {
		return cursor, err
	}
	if err = decoder.Decode(&struct{}{}); err != io.EOF {
		return cursor, errors.New("invalid cursor encoding")
	}
	if cursor.RecordedNS <= 0 || cursor.StartNS >= cursor.EndNS {
		return cursor, errors.New("invalid cursor bounds")
	}
	return cursor, nil
}
