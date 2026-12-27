package config

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// settingsSection is the section of settings.json this package owns.
const settingsSection = "config"

func configError(code seam.Code, cause, message string) error {
	return seam.TypedError{Code: code, Phase: seam.PhaseValidation, Retryability: seam.RetryAfterUserAction,
		Fallback: seam.FallbackNever, Resumption: seam.ResumptionNone, Presentation: seam.PresentationUserAction,
		Message: message, UnderlyingCause: seam.UnderlyingCause{Source: "config", Type: cause}}
}

func bootstrapPathDigest(path string) (string, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "absent", nil
	}
	if err != nil {
		return "", configError(seam.CodeConfigInvalid, "bootstrap_read_failed", "Cannot read the bootstrap configuration file.")
	}
	return digestBytes(data), nil
}

func digestBytes(data []byte) string {
	h := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(h[:])
}

// OpenAuthorityWithOptions chooses the first provider graph when it seeds.
func OpenAuthorityWithOptions(ctx context.Context, l *homes.Homes, seed Config, options InitialSeedOptions, log *slog.Logger) (*Authority, error) {
	if l == nil {
		return nil, configError(seam.CodePolicyUnavailable, "homes_missing", "Durable configuration is unavailable.")
	}
	if log == nil {
		log = slog.Default()
	}
	if seed.BootstrapConfigPath == "" {
		seed.BootstrapConfigPath = filepath.Join(seed.DataRoot, "gormlin.json")
	}
	var err error
	if options.ProfileRelocation != nil {
		seed, _, err = rebaseProfileConfig(seed, options.ProfileRelocation)
		if err != nil {
			return nil, err
		}
	}
	digest, err := bootstrapPathDigest(seed.BootstrapConfigPath)
	if err != nil {
		return nil, err
	}
	seed.BootstrapInputDigest = digest
	settings := l.Settings
	var raw json.RawMessage
	found, err := settings.Read(settingsSection, &raw)
	if err != nil {
		return nil, err
	}
	snapshot := Snapshot{Revision: 1}
	changed := false
	var timeoutClamp *storedEmbeddingTimeoutClamp
	migratedFace, state := "", "loaded"
	if !found {
		if options.FreshEmptyProviders && digest == "absent" {
			seed = freshEmptyProviderSeed(seed)
		}
		snapshot.Config, err = validateSnapshot(seed)
		if err != nil {
			return nil, err
		}
		state = "seeded"
	} else {
		var envUpgrade bool
		snapshot.Config, migratedFace, envUpgrade, timeoutClamp, err = decodeStoredConfig(raw)
		if err != nil {
			return nil, err
		}
		warnObsoleteStoredCronKey(log, raw)
		// Rules saved before they had a real folder get it now.
		rules := snapshot.Config.Security.Permissions
		changed = storeRealFolders(rules, rules) || envUpgrade || timeoutClamp != nil
	}
	changed = changed || !found
	if options.ProfileRelocation != nil {
		var relocated bool
		snapshot, relocated, err = applyProfileRelocation(options.ProfileRelocation, snapshot)
		if err != nil {
			return nil, err
		}
		changed = changed || relocated
	}
	if found {
		var rebased bool
		snapshot.Config, rebased = followOpenedRoot(snapshot.Config, seed, log)
		changed = changed || rebased
	}
	// A changed watched file or path is input to the live file layer, not a
	// reason to refuse the saved authority at startup.
	a := NewAuthority(snapshot.Config, log)
	a.homes, a.revision, a.createdNew = l, snapshot.Revision, !found
	a.publishPagePermissionsLocked() // authority has not escaped construction
	if changed {
		a.writeMu.Lock()
		err = a.persistLocked(snapshot.Config)
		a.writeMu.Unlock()
		if err != nil {
			return nil, err
		}
	}
	if migratedFace != "" {
		a.log.Info("palace tool face migrated", "module", "config", "receipt", true,
			"revision", snapshot.Revision, "face_id", migratedFace,
			"cause", "stored settings predate palace_tool_faces; the legacy palace_tool_face is now the one list entry and is written as the list at the next save")
	}
	if timeoutClamp != nil {
		a.log.Info("configuration embedding timeout clamped", "module", "config", "receipt", true,
			"field", "MemoryEmbeddingTimeout", "stored_seconds", timeoutClamp.Stored, "effective_seconds", timeoutClamp.Effective,
			"cause", "stored_timeout_not_representable",
			"effect", "the saved timeout is the largest a duration can represent; the clamped value is written at this open")
	}
	a.startConsumers()
	activeAuthority.Store(a)
	a.log.Info("configuration opened", "module", "config", "receipt", true, "state", state, "revision", snapshot.Revision,
		"bootstrap_file_present", digest != "absent", "provider_origin", snapshot.Config.ProviderOrigin, "persisted", changed)
	return a, nil
}

// decodeStoredConfig reads one saved config section and migrates its face
// selection to the list (palace_tool_faces_migrate.go). The second result is
// the ID a legacy stored `palace_tool_face` became, or "" when nothing migrated.
// The fourth is a saved embedding timeout the embedder cannot represent, which
// is clamped to the shared contract's ceiling (embedding_timeout_stored.go).
func decodeStoredConfig(raw []byte) (Config, string, bool, *storedEmbeddingTimeoutClamp, error) {
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return Config{}, "", false, nil, configError(seam.CodePolicyUnavailable, "snapshot_invalid", "The saved configuration cannot be read.")
	}
	if err := migrateStoredPresence(raw, &cfg); err != nil {
		return Config{}, "", false, nil, err
	}
	envUpgrade := openMCPEnvironment(cfg.MCPServers)
	if openWebSearchKey(&cfg) {
		envUpgrade = true
	}
	migratedFace, err := migrateStoredPalaceToolFaces(raw, &cfg)
	if err != nil {
		return Config{}, "", false, nil, configError(seam.CodePolicyUnavailable, "snapshot_invalid", "The saved configuration cannot be read.")
	}
	cfg.DebugModules = knownDebugModules(cfg.DebugModules)
	clamp := clampStoredEmbeddingTimeout(&cfg)
	cfg, err = validateSnapshot(cfg)
	if err != nil {
		return Config{}, "", false, nil, err
	}
	return cfg, migratedFace, envUpgrade, clamp, nil
}

// settingsNotSavedSentence is on the page while settings cannot be written;
// the next write that works withdraws it.
const settingsNotSavedSentence = "Free disk space or make Gormlin's settings folder writable. Your last settings change was not saved."

// persistLocked writes cfg to settings.json. The caller holds writeMu.
func (a *Authority) persistLocked(cfg Config, joined ...map[string]any) error {
	stored, err := configForStorage(cfg)
	if err != nil {
		return configError(seam.CodeConfigInvalid, "provider_state_persistence_hold", "Provider state uses a route descriptor that is not registered for durable configuration.")
	}
	finish := stageConfigSecrets(&stored)
	// A panic has an unknown outcome: retain staged material for readback.
	committed := true
	defer func() { finish(committed) }()
	sections := map[string]any{}
	for _, group := range joined {
		for key, value := range group {
			sections[key] = value
		}
	}
	sections[settingsSection] = stored
	if err := a.homes.Settings.WriteSections(sections); err != nil {
		committed = false
		a.log.Error("configuration persist failed", "module", "config", "revision", a.revision, "cause", err.Error(),
			diag.PersonCan, settingsNotSavedSentence)
		return err
	}
	committed = true
	// The write worked: the warning that settings could not be saved is over.
	diag.Withdraw(a.log, settingsNotSavedSentence)
	a.mu.Lock()
	a.unsavedLinks = nil
	a.mu.Unlock()
	return nil
}

// publishLocked saves next and makes it the live configuration: either the
// file write succeeds and the in-process state moves to it, or nothing changes. The caller holds writeMu.
func (a *Authority) publishLocked(next Snapshot, source string, joined ...map[string]any) error {
	// writeMu -> bindingMu -> mu. A native write finishes before a newer
	// desired snapshot is committed; native callbacks never acquire writeMu.
	a.palaceProfilesBindingMu.Lock()
	defer a.palaceProfilesBindingMu.Unlock()
	if err := a.persistLocked(next.Config, joined...); err != nil {
		return err
	}
	a.mu.Lock()
	previous := a.revision
	previousBlockPopups := a.config.BlockPopupsInPrivateTabs
	previousAuthority := a.config.StandingAgentFullAuthority
	a.config, a.revision, a.source = cloneConfig(next.Config), next.Revision, source
	a.publishPagePermissionsLocked()
	if next.palaceProfilesEdit {
		a.palaceProfilesIntent = next.Revision
	}
	a.mu.Unlock()
	a.log.Info("configuration published", "module", "config", "previous_revision", previous,
		"revision", next.Revision, "source", source)
	if previousBlockPopups != next.Config.BlockPopupsInPrivateTabs {
		a.log.Info("browser private popup setting changed", "module", "browser", "receipt", true,
			"from", previousBlockPopups, "to", next.Config.BlockPopupsInPrivateTabs, "source", source, "config_revision", next.Revision)
	}
	a.logStandingAgentAuthorityChanges(previousAuthority, next.Config.StandingAgentFullAuthority, next.Revision, source)
	return nil
}

// activeSnapshot is the live configuration, re-validated so time-dependent
// normalization (expired limit windows) is evaluated at read time.
func (a *Authority) activeSnapshot() (Snapshot, error) {
	a.mu.RLock()
	snapshot := a.snapshotLocked()
	a.mu.RUnlock()
	cfg, err := validateSnapshot(snapshot.Config)
	if err != nil {
		return Snapshot{}, err
	}
	snapshot.Config = cfg
	return snapshot, nil
}
