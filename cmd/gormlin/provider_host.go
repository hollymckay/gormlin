package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"

	"github.com/jeffpierce/gormlin/internal/config"
	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/providerhost"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
	"github.com/jeffpierce/gormlin/internal/usage"
)

// startHostProviders is headless startup's one attempt. It returns only after
// the runtime and durable configuration agree and CLI writers are admitted.
// A failure is logged once by its retry loop (retryHeadlessProviderStartup),
// which tries again, so it writes no failure line of its own.
func startHostProviders(ctx context.Context, authority *config.Authority, db *homes.Homes, usageStore *usage.Store, flags cliFlags, log *slog.Logger, registry *tools.Registry, startConfig func() error) (*providerhost.Resources, error) {
	resources, options, err := openHostProviderResources(ctx, authority, db, usageStore, flags, log, registry)
	if err != nil {
		return nil, err
	}
	if resources == nil {
		if err := startConfig(); err != nil {
			return nil, err
		}
		log.Info("provider host ready", "module", "config", "receipt", true, "mode", "legacy", "configuration_revision", authority.Current().Revision)
		return nil, nil
	}
	if _, err = providerhost.Bootstrap(ctx, resources, authority, options); err != nil {
		return nil, errors.Join(err, closeHostProviders(resources, log))
	}
	if err = startConfig(); err != nil {
		return nil, errors.Join(err, closeHostProviders(resources, log))
	}
	actual := resources.Runtime.Diagnostics()
	if actual.Held {
		return nil, errors.Join(fmt.Errorf("provider host: runtime is held after bootstrap"), closeHostProviders(resources, log))
	}
	log.Info("provider host ready", "module", "config", "receipt", true, "mode", "coordinated", "configuration_revision", actual.ActiveRevision, "binding_count", actual.ActiveBindings)
	return resources, nil
}

// providerStartupFailureAttributes names a provider startup failure for a retry
// line on both boot paths. A typed error gives its typed cause fields and its
// whole text (error: diag.ErrorText), which includes what it wraps, such as
// the settings read under startup_read_failed; an untyped one gives its type
// and text.
func providerStartupFailureAttributes(err error) []any {
	var typed seam.TypedError
	if errors.As(err, &typed) {
		attributes := []any{"cause_type", typed.UnderlyingCause.Type,
			"cause_source", typed.UnderlyingCause.Source, "code", typed.Code}
		if typed.Phase != "" {
			attributes = append(attributes, "cause_stage", typed.Phase)
		}
		return append(attributes, "error", diag.ErrorText(err))
	}
	return []any{"cause_type", fmt.Sprintf("%T", err), "cause", diag.ErrorText(err)}
}

// This is an optional legacy/default discovery hint. Each normalized route
// validates and prepares its own executable; one bad route cannot stop Open.
func providerHostBinary(snapshot config.Snapshot, flags cliFlags) (string, error) {
	if snapshot.Config.Providers == nil {
		return flags.codexExecutable, nil
	}
	for _, route := range snapshot.Config.Providers.Desired.Routes {
		if !route.Enabled || route.TypeID != routeTypeCodexAppServer {
			continue
		}
		var settings struct{ Executable string }
		if json.Unmarshal(route.Settings, &settings) == nil && filepath.IsAbs(settings.Executable) && !strings.ContainsAny(settings.Executable, "\r\n\x00{}%$") {
			return settings.Executable, nil
		}
	}
	return "", nil
}

func closeHostProviders(resources *providerhost.Resources, log *slog.Logger) error {
	if resources == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), providerhost.ShutdownTimeout)
	defer cancel()
	err := resources.Close(ctx)
	state, _ := resources.ObserveClose()
	if !state.Retired {
		// The process ends all the same: a cleanup that cannot settle would
		// otherwise keep it forever. The marker says so to the next start.
		noteShutdownIncomplete([]string{"provider-host"})
		err = errors.Join(err, ctx.Err())
	}
	if err != nil {
		log.Error("provider host shutdown failed", append([]any{"module", "config", "receipt", true,
			"cause", err.Error(), "effect", "some_provider_resources_may_not_have_closed"}, resources.ShutdownProgress()...)...)
	} else {
		log.Info("provider host shutdown complete", append([]any{"module", "config", "receipt", true},
			resources.ShutdownProgress()...)...)
	}
	return err
}
