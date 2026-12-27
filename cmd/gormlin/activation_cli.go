package main

// activation_cli.go -- the two startup edges of the activation route, kept out
// of main.go and boot.go so both stay under the house line limit.
//
//   - claimWindowInstance forwards only after boot resolves the effective root.
//   - openActivationRoute runs in the host that owns the window: it claims the
//     data root, listens for forwarded activations, and registers the protocol
//     that makes the click possible in the first place.

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"runtime"
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/alerts"
	"github.com/jeffpierce/gormlin/internal/singleinstance"
)

// forwardDeadline is the absolute budget for dial and exchange. Expiry cancels
// pending I/O, then waits for exact kernel completion before releasing its
// resources; a delayed cancellation completion can extend wall-clock return.
const forwardDeadline = 5 * time.Second

// openActivationRoute attaches the pre-boot claim to the activation consumer
// and registers the gormlin: protocol unless the diagnostic flag suppresses
// only that OS registration. Listening and local activation delivery remain on.
//
// Protocol registration failure is reported without undoing profile ownership.
func openActivationRoute(relay *activationRelay, holder *singleinstance.Holder, launchRoot string, activationURI string, noActivationRegistration bool, log *slog.Logger) func() {
	// The cold-start click precedes clicks forwarded by later launches.
	// Queue it before starting the listener so it cannot overwrite newer intent.
	if activationURI != "" {
		relay.Deliver(activationURI)
	}
	relay.watch(holder)
	log.Info("boot receipt", append([]any{"stage", "single-instance"}, holder.Receipt()...)...)

	if noActivationRegistration {
		log.Info("activation protocol registration skipped", "module", "alerts", "receipt", true,
			"stage", "activation-protocol", "flag", "--no-activation-registration",
			"registration", "skipped", "listener", "active", "activation_routing", "active",
			"normal_os_activation_qualified", false,
			"effect", "this_launch_does_not_register_the_os_gormlin_protocol_handler")
	} else if runtime.GOOS == "linux" {
		log.Info("boot receipt", "module", "alerts", "receipt", true, "stage", "activation-protocol",
			"registration", "not_required", "activation_receiver", "linux-notification-action",
			"effect", "desktop_actions_return_to_the_originating_process")
	} else {
		executable, execErr := os.Executable()
		if execErr != nil {
			log.Warn("activation protocol not registered", "effect", "notification_clicks_do_not_activate_gormlin", "module", "alerts", "receipt", true,
				"stage", "activation-protocol", "error_type", fmt.Sprintf("%T", execErr), "error", execErr.Error())
		} else if registration, regErr := alerts.RegisterActivationProtocol(executable, launchRoot, log); regErr != nil {
			// A host with no protocol handler to register (Linux) is a designed state;
			// on Windows or macOS the same error means notification clicks cannot activate Gormlin.
			level := slog.LevelWarn
			if runtime.GOOS != "windows" && runtime.GOOS != "darwin" {
				level = slog.LevelInfo
			}
			log.Log(context.Background(), level, "activation protocol not registered", "module", "alerts", "receipt", true,
				"stage", "activation-protocol", "key", registration.Key, "effect", "notification_clicks_do_not_activate_gormlin",
				"error_type", fmt.Sprintf("%T", regErr), "error", regErr.Error())
		} else {
			log.Info("boot receipt", "module", "cli", "receipt", true, "stage", "activation-protocol",
				"key", registration.Key, "changed", registration.Changed)
		}
	}

	return releaseInstance(holder, log)
}

// Called only after data consumers and the diagnostic file writer stop.
// A nil holder releases nothing and writes no release receipt.
func releaseInstance(holder *singleinstance.Holder, log *slog.Logger) func() {
	if holder == nil {
		return func() {}
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			if closeErr := holder.Close(); closeErr != nil {
				log.Warn("single instance release failed", "effect", "single_instance_claim_released_by_process_exit_instead", "module", "singleinstance", "receipt", true,
					"error_type", fmt.Sprintf("%T", closeErr), "error", closeErr.Error())
				return
			}
			log.Info("shutdown receipt", "module", "singleinstance", "receipt", true,
				"stage", "single-instance", "role", string(holder.Role()))
		})
	}
}
