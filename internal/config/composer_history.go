package config

import "github.com/jeffpierce/gormlin/internal/seam"

// The chat box keeps this many sent messages for Up/Down recall. The bound
// caps the browser storage the history can use; lowering it drops the oldest
// entries the next time a message is sent.
const (
	DefaultComposerHistoryEntries = 1024
	MaxComposerHistoryEntries     = 65536
)

func validateComposerHistory(c Config) error {
	if c.ComposerHistoryEntries < 1 || c.ComposerHistoryEntries > MaxComposerHistoryEntries {
		return &FieldError{Field: "ComposerHistoryEntries", Reason: "must be between 1 and 65536"}
	}
	return nil
}

func applyComposerHistoryGeneral(c Config, p *seam.GeneralPatch) Config {
	if p != nil && p.ComposerHistoryEntries != nil {
		c.ComposerHistoryEntries = *p.ComposerHistoryEntries
	}
	return c
}
