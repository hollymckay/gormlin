package providerhost

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/config"
	"github.com/jeffpierce/gormlin/internal/providerconfig"
)

// configuredCodexInstallation reads the locator from the current configuration
// authority. It never falls through to a machine-wide search: a configured
// route is the selection for this host, and its installation follows the CLI
// path the Codex app records for itself, so an update that moves the executable
// is picked up on the next resolution.
func configuredCodexInstallation(ctx context.Context, authority *config.Authority) (providerconfig.NativeInstallation, string, bool, error) {
	if authority == nil {
		return providerconfig.NativeInstallation{}, "", false, nil
	}
	snapshot, err := authority.Read(ctx)
	if err != nil {
		return providerconfig.NativeInstallation{}, "", false, err
	}
	if snapshot.Config.Providers == nil {
		return providerconfig.NativeInstallation{}, "", false, nil
	}
	for _, route := range snapshot.Config.Providers.Desired.Routes {
		if !route.Enabled || route.TypeID != providerconfig.RouteTypeOpenAISubscriptionAppServer {
			continue
		}
		selection, err := decodeProcessInstallation(route.TypeID, route.Settings)
		if err != nil {
			return providerconfig.NativeInstallation{}, "", false, err
		}
		return selection, route.ID, true, nil
	}
	return providerconfig.NativeInstallation{}, "", false, nil
}

// selectedCodexInstallation is shared by enrollment-side observations. When a
// configuration authority exists it is definitive; Resources is only a legacy
// locator source for controlled callers that have no authority.
func selectedCodexInstallation(ctx context.Context, authority *config.Authority, resources *Resources) (providerconfig.NativeInstallation, string, bool, error) {
	if authority != nil {
		return configuredCodexInstallation(ctx, authority)
	}
	if resources == nil {
		return providerconfig.NativeInstallation{}, "", false, nil
	}
	path := resources.NativeExecutable()
	if path == "" {
		return providerconfig.NativeInstallation{}, "", false, nil
	}
	selection := providerconfig.CodexInstallationForPath(path)
	if err := selection.Validate(); err != nil {
		return providerconfig.NativeInstallation{}, "", false, err
	}
	return selection, "legacy-resource", true, nil
}
