package pricing

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (s *Store) refresh(ctx context.Context, vendor string) (seam.PricingRefreshReply, error) {
	source, ok := s.source(vendor)
	if !ok {
		return seam.PricingRefreshReply{}, fmt.Errorf("pricing: unsupported vendor")
	}
	observed := time.Now().UTC()
	observationID := seam.NewOpaqueID()
	body, hash, err := fetchDocument(ctx, s.client, source, sourceMediaType(vendor))
	if err != nil {
		return s.recordFailure(ctx, vendor, source, observed, observationID, "fetch_failed", err.Error(), "", nil)
	}
	supplement := s.fetchSupplement(ctx, vendor)
	page, err := parseSource(ctx, vendor, body, supplement, s.inventory)
	if err != nil {
		attrs := append([]any{"module", "pricing", "operation_id", string(observationID), "vendor_id", vendor,
			"parser_version", parserVersion, "failure_cause", err.Error()}, scanAnchors(vendor, body)...)
		s.log.Debug("published pricing parse anchors", attrs...)
		return s.recordFailure(ctx, vendor, source, observed, observationID, "parse_failed", err.Error(), hash, body)
	}
	if hash == "" {
		sum := sha256.Sum256(body)
		hash = hex.EncodeToString(sum[:])
	}
	snapshot := seam.PricingSnapshot{SnapshotID: seam.NewOpaqueID(), VendorID: vendor,
		SourceURL: source, ContentSHA256: hash, ObservedAt: observed, EffectiveDate: page.effectiveDate,
		ParserVersion: parserVersion, CalculationVersion: seam.PricingCalculationV1,
		Currency: page.currency, Rates: make([]seam.PricingRate, 0, len(page.rates))}
	for _, item := range page.rates {
		snapshot.Rates = append(snapshot.Rates, item.rate)
	}
	if vendor == "openai" {
		// The image models' token rates ride in the same snapshot under their
		// own model IDs; a failure here leaves only those images unpriced.
		imageRates, cause := openAIImageToolRates(supplement)
		snapshot.Rates = append(snapshot.Rates, imageRates...)
		if cause != "" {
			s.log.Warn("published image-token rates unavailable", "module", "pricing", "operation_id", string(observationID),
				"vendor_id", vendor, "effect", "images made by OpenAI's hosted image tool are shown unpriced", "cause", cause)
		} else {
			s.log.Info("published image-token rates read", "receipt", true, "module", "pricing", "operation_id", string(observationID),
				"vendor_id", vendor, "rate_count", len(imageRates))
		}
	}
	status := seam.PricingStatus{ObservationID: observationID, VendorID: vendor, SourceURL: source, State: "available",
		LastObservedAt: &observed, LastSuccessAt: &observed, EffectiveDate: page.effectiveDate,
		ContentSHA256: hash, ParserVersion: parserVersion, SnapshotID: snapshot.SnapshotID}
	if err = s.saveSnapshot(ctx, snapshot, status); err != nil {
		return seam.PricingRefreshReply{}, err
	}
	s.log.Info("published pricing source refreshed", append([]any{"receipt", true, "module", "pricing", "operation_id", string(observationID),
		"vendor_id", vendor, "state", status.State, "snapshot_id", string(snapshot.SnapshotID),
		"parser_version", parserVersion, "rate_count", len(snapshot.Rates), "content_sha256", hash,
		"inventory_authority", page.identityMapping.Authority,
		"inventory_error_cause", page.identityMapping.ErrorCause,
		"identity_count", page.identityMapping.IdentityCount,
		"mapped_rate_count", page.identityMapping.MappedRateCount,
		"unmapped_rate_count", page.identityMapping.UnmappedCount}, bandAttrs(vendor, page.bands)...)...)
	if vendor == "ollama" {
		s.log.Info("pricing.source.observed", "receipt", true, "module", "pricing", "operation_id", string(observationID),
			"decision", "snapshot_saved", "cause", "published_pricing_table_parsed", "vendor_id", vendor,
			"rows_parsed", page.ollama.Rows, "models_parsed", page.ollama.Models,
			"off_peak_rows", page.ollama.OffPeakRows, "off_peak_window", page.ollama.OffPeakWindow,
			"snapshot_id", string(snapshot.SnapshotID))
		s.reportOffPeakHours(string(observationID), page.ollama, hash)
	}
	s.unreadable.Recover(s.log, vendor, sourceName(vendor)+"'s price page can be read again", "module", "pricing",
		"operation_id", string(observationID), "vendor_id", vendor, "snapshot_id", string(snapshot.SnapshotID))
	s.logBandWarnings(string(observationID), vendor, page.bands)
	s.logMappingDebug(string(observationID), vendor, page.identityMapping)
	return seam.PricingRefreshReply{Status: status, Snapshot: &snapshot}, nil
}

func (s *Store) recordFailure(ctx context.Context, vendor, source string, at time.Time, observationID seam.OpaqueID, code, cause, hash string, body []byte) (seam.PricingRefreshReply, error) {
	status := seam.PricingStatus{ObservationID: observationID, VendorID: vendor, SourceURL: source, State: "refresh_failed",
		LastObservedAt: &at, ContentSHA256: hash, ParserVersion: parserVersion,
		FailureCode: code, FailureCause: cause}
	old, _ := s.latestSnapshot(ctx, vendor)
	if old != nil {
		status.LastSuccessAt = &old.ObservedAt
		status.EffectiveDate = old.EffectiveDate
		status.SnapshotID = old.SnapshotID
	}
	if err := s.saveFailure(ctx, status); err != nil {
		return seam.PricingRefreshReply{}, err
	}
	// A page that could not be fetched (offline, vendor unreachable) leaves the last good snapshot in
	// force and clears itself on the next refresh: INFO. A page that fetched but no longer parses
	// means the vendor changed its layout and the parser needs fixing: WARN, once per page content.
	if code == "fetch_failed" {
		s.log.Info("published pricing source refresh failed", "module", "pricing", "operation_id", string(observationID),
			"vendor_id", vendor, "failure_code", code, "failure_cause", cause, "effect", "prices stay at the last good snapshot until the source refreshes", "content_sha256", hash,
			"last_good_snapshot_id", string(status.SnapshotID))
	} else {
		s.reportUnreadablePage(status, body)
	}
	return seam.PricingRefreshReply{Status: status, Snapshot: old}, nil
}

func (s *Store) saveSnapshot(ctx context.Context, snapshot seam.PricingSnapshot, status seam.PricingStatus) error {
	if status.ObservationID == "" {
		status.ObservationID = seam.NewOpaqueID()
	}
	if dropped := s.mem.addSnapshot(snapshot, status); dropped > 0 {
		s.log.Debug("pricing: older snapshots dropped from memory", "module", "pricing", "vendor_id", snapshot.VendorID,
			"dropped", dropped, "bound", maxSnapshotsPerVendor)
	}
	return nil
}

func (s *Store) saveFailure(ctx context.Context, status seam.PricingStatus) error {
	if status.ObservationID == "" {
		status.ObservationID = seam.NewOpaqueID()
	}
	s.mem.addFailure(status)
	return nil
}

func stamp(at time.Time) string { return at.UTC().Format(time.RFC3339Nano) }
