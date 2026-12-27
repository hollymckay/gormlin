package credentialauthority

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"runtime"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/secretstore"
)

const maxProtectedMaterial = 128 * 1024

// LegacyMaterialError reports a closed reason that an earlier platform blob
// could not be recovered. It never carries the blob, key bytes or OS text.
type LegacyMaterialError struct{ Cause string }

func (e *LegacyMaterialError) Error() string {
	return "legacy provider material could not be recovered"
}

// ProtectedMaterialStore is the sole owner of provider API-key material.
// settings.json holds the non-secret coordinates and the protected form of the
// key: DPAPI ciphertext on Windows, a keychain reference on macOS/Linux. When
// no store is available the row stays plaintext and Admin shows why
// (material_platform.go, internal/secretstore).
type ProtectedMaterialStore struct {
	db     *homes.Homes
	labels AccountLabels
}

// UseAccountLabels lets the unreadable-key sentence name the account.
func (s *ProtectedMaterialStore) UseAccountLabels(labels AccountLabels) {
	if s != nil {
		s.labels = labels
	}
}

func NewProtectedMaterialStore(db *homes.Homes) *ProtectedMaterialStore {
	return &ProtectedMaterialStore{db: db}
}

func (s *ProtectedMaterialStore) PutAPIKey(ctx context.Context, sourceID, accountID, providerID, routeTypeID string, key []byte) error {
	return s.putAPIKey(ctx, sourceID, accountID, providerID, routeTypeID, key, nil)
}

func (s *ProtectedMaterialStore) putAPIKey(_ context.Context, sourceID, accountID, providerID, routeTypeID string, key []byte, prior *MaterialSnapshot) error {
	if s == nil || s.db == nil || sourceID == "" || accountID == "" || providerID == "" || routeTypeID == "" || len(key) == 0 || len(key) > maxProtectedMaterial {
		return errors.New("protected provider material coordinates are invalid")
	}
	payload, err := encodeMaterial(sourceID, accountID, providerID, routeTypeID, key)
	if err != nil {
		return err
	}
	defer zeroMaterial(payload)
	protected, _, err := protectProviderMaterial(sourceID, payload)
	if err != nil {
		return err
	}
	defer zeroMaterial(protected)
	err = s.materialMutate("put", func(rows []materialRow) ([]materialRow, error) {
		if prior != nil && !prior.matches(rows) {
			return nil, errors.New("provider material changed before replacement")
		}
		for i := range rows {
			if rows[i].SourceID == sourceID {
				if rows[i].AccountID != accountID || rows[i].ProviderID != providerID || rows[i].RouteTypeID != routeTypeID {
					return nil, errors.New("provider material identity mismatch")
				}
				rows[i].Blob = append([]byte(nil), protected...)
				return rows, nil
			}
		}
		return append(rows, materialRow{SourceID: sourceID, AccountID: accountID, ProviderID: providerID, RouteTypeID: routeTypeID, Blob: append([]byte(nil), protected...)}), nil
	})
	if err != nil {
		releaseReplaced(sourceID, protected)
	}
	if err == nil {
		// A replaced key is a key that can be read: what was said about the old one is over.
		KeysTold.Over(slog.Default(), sourceID)
	}
	if err == nil && prior != nil {
		prior.candidate = append([]byte(nil), protected...)
	}
	// Keep formerly published versions: snapshots and copied profiles can still
	// reference them. Only unpublished material is safe to automatically remove.
	return err
}

// releaseReplaced drops the keychain item a replaced or deleted row pointed
// at. The row is already gone, so a failure is logged, not returned.
func releaseReplaced(sourceID string, blob []byte) {
	if err := releaseProviderMaterial(blob); err != nil {
		slog.Default().Warn("provider material keychain item not removed", "effect", "a keychain item for a removed or replaced key stays until deleted by hand", "module", "credential", "source_id", sourceID, "cause", err.Error())
	}
}

func (s *ProtectedMaterialStore) ReadAPIKey(ctx context.Context, sourceID, accountID, providerID, routeTypeID string) ([]byte, error) {
	if key, matched, err := s.readPrepared(ctx, sourceID, accountID, providerID, routeTypeID); matched {
		return key, err
	}
	key, err := s.readAPIKey(ctx, sourceID, accountID, providerID, routeTypeID, 0)
	if err == nil {
		KeysTold.Over(slog.Default(), sourceID)
	}
	return key, err
}

func (s *ProtectedMaterialStore) readAPIKey(ctx context.Context, sourceID, accountID, providerID, routeTypeID string, retry int) ([]byte, error) {
	if s == nil || s.db == nil || sourceID == "" || accountID == "" || providerID == "" || routeTypeID == "" {
		return nil, errors.New("protected provider material coordinates are invalid")
	}
	row, found, err := s.materialRead(sourceID)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, errors.New("protected provider material unavailable")
	}
	protected := row.Blob
	if row.AccountID != accountID || row.ProviderID != providerID || row.RouteTypeID != routeTypeID {
		zeroMaterial(protected)
		return nil, errors.New("protected provider material identity mismatch")
	}
	payload, wasProtected, err := unprotectProviderMaterial(protected)
	if err != nil {
		slog.Default().Error("provider material could not be opened", "effect", "the saved key cannot be read, so requests through this account fail until it is re-entered", "module", "credential", "source_id", sourceID, "account_id", accountID, "store", secretstore.Method(), "cause", err.Error(),
			diag.PersonCan, KeysTold.Say(sourceID, KeyUnreadableSentence(s.labels.Name(accountID))))
		zeroMaterial(protected)
		return nil, fmt.Errorf("protected provider material unavailable: %w", err)
	}
	defer zeroMaterial(payload)
	key, err := decodeMaterial(payload, sourceID, accountID, providerID, routeTypeID)
	if err != nil {
		// Builds before the pre-polish material change stored this same payload
		// inside an OS-protected blob. Recover it once, without an unlock UI, and
		// replace only the blob we read so a concurrent key replacement wins.
		legacy, legacyErr := recoverLegacyProviderMaterial(protected)
		if legacyErr != nil {
			zeroMaterial(protected)
			return nil, &LegacyMaterialError{Cause: legacyMaterialCause(legacyErr)}
		}
		defer zeroMaterial(legacy)
		key, legacyErr = decodeMaterial(legacy, sourceID, accountID, providerID, routeTypeID)
		if legacyErr != nil {
			zeroMaterial(protected)
			return nil, &LegacyMaterialError{Cause: "legacy_blob_unauthentic"}
		}
		wasProtected = true // the legacy blob is rewritten below, protected
		if replaceErr := s.rewriteMaterial(ctx, sourceID, protected, legacy, "legacy"); replaceErr != nil {
			zeroMaterial(protected)
			zeroMaterial(key)
			if retry == 0 && errors.Is(replaceErr, errLegacyMaterialChanged) {
				return s.readAPIKey(ctx, sourceID, accountID, providerID, routeTypeID, 1)
			}
			return nil, replaceErr
		}
		slog.Default().Info("legacy provider material recovered", "module", "credential", "source_id", sourceID, "account_id", accountID, "platform", runtime.GOOS, "rewritten", true)
	}
	if !wasProtected {
		if upErr := s.rewriteMaterial(ctx, sourceID, protected, payload, "plaintext"); upErr != nil && !errors.Is(upErr, errLegacyMaterialChanged) {
			zeroMaterial(protected)
			zeroMaterial(key)
			return nil, upErr
		}
	}
	zeroMaterial(protected)
	return key, nil
}

var errLegacyMaterialChanged = errors.New("provider material changed during legacy recovery")

func legacyMaterialCause(err error) string {
	var legacy *LegacyMaterialError
	if errors.As(err, &legacy) && legacy != nil && legacy.Cause != "" {
		return legacy.Cause
	}
	return "legacy_material_unavailable"
}

// rewriteMaterial protects payload and swaps it in for oldBlob, only while the
// row still holds oldBlob. from names what the old row was ("legacy" or
// "plaintext") for the receipt.
func (s *ProtectedMaterialStore) rewriteMaterial(_ context.Context, sourceID string, oldBlob, payload []byte, from string) error {
	blob, sealed, err := protectProviderMaterial(sourceID, payload)
	if err != nil {
		return err
	}
	defer zeroMaterial(blob)
	if !sealed && from == "plaintext" {
		return nil // already plaintext and the store is still unavailable; the notice stands
	}
	err = s.materialMutate("rewrite-"+from, func(rows []materialRow) ([]materialRow, error) {
		return replaceBlobIf(rows, sourceID, oldBlob, blob)
	})
	if err != nil {
		if sealed {
			releaseReplaced(sourceID, blob)
		}
		return err
	}
	if sealed {
		slog.Default().Info("provider material protected in place", "module", "credential", "receipt", true, "source_id", sourceID, "from", from, "store", secretstore.Method())
	}
	return nil
}

func (s *ProtectedMaterialStore) DeleteAPIKey(_ context.Context, sourceID string) error {
	if s == nil || s.db == nil || sourceID == "" {
		return errors.New("protected provider material coordinates are invalid")
	}
	var removed []byte
	err := s.materialMutate("delete", func(rows []materialRow) ([]materialRow, error) {
		for _, row := range rows {
			if row.SourceID == sourceID {
				removed = row.Blob
			}
		}
		return withoutSource(rows, sourceID), nil
	})
	if err == nil && removed != nil {
		// Retain published material for copied profiles/backups; remove only this row.
		secretstore.ClearNotice(materialSubject(sourceID))
	}
	return err
}

func encodeMaterial(sourceID, accountID, providerID, routeTypeID string, key []byte) ([]byte, error) {
	parts := [][]byte{[]byte(sourceID), []byte(accountID), []byte(providerID), []byte(routeTypeID), key}
	size := 4
	for _, part := range parts {
		if len(part) > 65535 {
			return nil, errors.New("protected provider material field is too long")
		}
		size += 2 + len(part)
	}
	if size > maxProtectedMaterial {
		return nil, errors.New("protected provider material is too large")
	}
	out := make([]byte, size)
	copy(out, []byte("GORMAPI1"))
	offset := 4
	for _, part := range parts {
		binary.BigEndian.PutUint16(out[offset:offset+2], uint16(len(part)))
		offset += 2
		copy(out[offset:], part)
		offset += len(part)
	}
	return out, nil
}

func decodeMaterial(payload []byte, sourceID, accountID, providerID, routeTypeID string) ([]byte, error) {
	if len(payload) < 4 || string(payload[:4]) != "GORM" {
		return nil, errors.New("protected provider material is corrupt")
	}
	parts := make([][]byte, 5)
	offset := 4
	for i := range parts {
		if offset+2 > len(payload) {
			return nil, errors.New("protected provider material is corrupt")
		}
		n := int(binary.BigEndian.Uint16(payload[offset : offset+2]))
		offset += 2
		if n > len(payload)-offset {
			return nil, errors.New("protected provider material is corrupt")
		}
		parts[i] = append([]byte(nil), payload[offset:offset+n]...)
		offset += n
	}
	if offset != len(payload) || string(parts[0]) != sourceID || string(parts[1]) != accountID || string(parts[2]) != providerID || string(parts[3]) != routeTypeID || len(parts[4]) == 0 {
		return nil, errors.New("protected provider material identity mismatch")
	}
	key := append([]byte(nil), parts[4]...)
	for i := range parts {
		zeroMaterial(parts[i])
	}
	return key, nil
}
