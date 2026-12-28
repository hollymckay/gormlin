package providerhost

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"time"

	"github.com/jeffpierce/gormlin/internal/applink"
	"github.com/jeffpierce/gormlin/internal/codexsignin"
	"github.com/jeffpierce/gormlin/internal/credentialauthority"
	"github.com/jeffpierce/gormlin/internal/credentialsource"
	"github.com/jeffpierce/gormlin/internal/providerconfig"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/siwc"
)

// LaunchAccountSignIn opens `codex login` in a visible terminal with
// CODEX_HOME set to the exact home this Codex account reads its login from,
// using the Codex executable the account's own route selected. The operator
// signs in through Codex; when login writes auth.json there, the account's
// unavailable route is retried by route recovery (at most ~10 s later) and
// picks the login up. Nothing here reads the login or the terminal.
func (a *AccountAdmin) LaunchAccountSignIn(ctx context.Context, request seam.ProviderAccountSignIn, endpoint seam.SurfaceEndpoint) (seam.ProviderAccountSignInReply, error) {
	var out seam.ProviderAccountSignInReply
	if ctx == nil || a == nil || a.config == nil || a.resources == nil || a.resources.Credentials == nil {
		return out, accountError(seam.CodeRouteUnavailable, "account_admin_unavailable")
	}
	if !enrollmentText(string(request.CommandID)) || !enrollmentText(request.AccountID) {
		return out, accountError(seam.CodeProtocolUnqualified, "account_request_invalid")
	}
	snapshot, err := a.config.Read(ctx)
	if err != nil || snapshot.Config.Providers == nil {
		return out, accountError(seam.CodeRouteUnavailable, "account_configuration_unavailable")
	}
	desired := snapshot.Config.Providers.Desired
	var route providerconfig.Route
	for _, candidate := range desired.Routes {
		if candidate.AccountID == request.AccountID && (candidate.TypeID == providerconfig.RouteTypeOpenAISubscriptionAppServer ||
			candidate.TypeID == providerconfig.RouteTypeOpenAISubscriptionResponses) {
			if route.ID != "" {
				return out, accountError(seam.CodeConfigConflict, "account_signin_ambiguous")
			}
			route = candidate
		}
	}
	if route.ID == "" {
		return out, signInError("account_signin_not_codex", "")
	}
	sourceID := ""
	for _, ref := range desired.Credentials {
		if ref.ID == route.CredentialID {
			sourceID = ref.SourceID
		}
	}
	summaries, err := sourceSummariesByID(ctx, a.resources.Credentials)
	if err != nil {
		return out, accountError(seam.CodeCredentialUnavailable, "account_source_lookup_unavailable")
	}
	source, ok := summaries[sourceID]
	if route.TypeID == providerconfig.RouteTypeOpenAISubscriptionResponses {
		if !ok || source.AccountID != request.AccountID || source.Kind != credentialsource.OpenAISubscriptionSource {
			return out, accountError(seam.CodeConfigConflict, "account_credential_missing")
		}
		if err := a.resources.signInChatGPT(ctx, sourceID); err != nil {
			return out, err
		}
		// A route parked after failed tries would wait up to recoveryParkedRetry for the new sign-in.
		if err := a.resources.ReactivateRoutes(ctx, a.config, []string{route.ID}); err != nil {
			a.log.Warn("chatgpt route not recovered after its sign-in", "module", "providerhost", "receipt", true, "command_id", request.CommandID,
				"account_id", request.AccountID, "route_instance_id", route.ID, "effect", "the sign-in is saved; the route stays unavailable until its next retry", "cause", err.Error())
		}
		return seam.ProviderAccountSignInReply{SchemaVersion: seam.ProviderAccountSignInSchema, CommandID: request.CommandID,
			AccountID: request.AccountID, State: "signed_in"}, nil
	}
	if !ok || source.Class != credentialauthority.SourceClassSignInFile || !filepath.IsAbs(source.Path) {
		return out, accountError(seam.CodeConfigConflict, "account_credential_missing")
	}
	home := filepath.Dir(source.Path)
	installation, err := decodeProcessInstallation(route.TypeID, route.Settings)
	if err != nil {
		return out, signInError("account_signin_codex_unresolved", home)
	}
	resolved := resolveCodexInstallation(installation, a.log, string(request.CommandID))
	if resolved.Path == "" {
		return out, signInError("account_signin_codex_unresolved", home)
	}
	plan, err := codexsignin.NewPlan(resolved.Path, home)
	if err != nil {
		a.log.Info("codex account sign-in refused", "module", "providerhost", "receipt", true, "command_id", request.CommandID,
			"account_id", request.AccountID, "sign_in_home", home, "codex_path", resolved.Path, "cause", codexsignin.Cause(err))
		return out, signInError("account_signin_path_not_launchable", home)
	}
	if err := codexsignin.Launch(ctx, plan); err != nil {
		a.log.Warn("codex account sign-in launch failed", "effect", "the Codex sign-in was not started; the operator is told the command to run by hand", "module", "providerhost", "receipt", true, "command_id", request.CommandID,
			"account_id", request.AccountID, "sign_in_home", home, "command_line", plan.CommandLine(), "cause", codexsignin.Cause(err))
		return out, signInError("account_signin_launch_failed", plan.CommandLine())
	}
	a.resources.codexLogins.markSignInLaunched(sourceID, request.AccountID, home, time.Now().UTC())
	a.log.Info("codex account sign-in launched", "module", "providerhost", "receipt", true, "command_id", request.CommandID,
		"account_id", request.AccountID, "route_instance_id", route.ID, "source_id", sourceID, "sign_in_home", home,
		"command_line", plan.CommandLine())
	return seam.ProviderAccountSignInReply{SchemaVersion: seam.ProviderAccountSignInSchema, CommandID: request.CommandID,
		AccountID: request.AccountID, State: "launched", SignInLocation: home, CommandLine: plan.CommandLine()}, nil
}

func (r *Resources) signInChatGPT(ctx context.Context, sourceID string) error {
	if r.SIWC == nil {
		return signInError("chatgpt_store_unavailable", "")
	}
	if err := r.SIWC.SignIn(ctx, sourceID, applink.Open); err != nil {
		cause := "chatgpt_signin_failed"
		switch {
		case errors.Is(err, siwc.ErrBrowser):
			cause = "chatgpt_browser_failed"
		case errors.Is(err, credentialauthority.ErrSIWCSuperseded):
			cause = "chatgpt_signin_superseded"
		case errors.Is(err, context.Canceled):
			cause = "chatgpt_signin_cancelled"
		case errors.Is(err, credentialauthority.ErrSIWCStore):
			cause = "chatgpt_store_unavailable"
			slog.Default().Error("chatgpt sign-in store not readable", "module", "providerhost", "receipt", true, "source_id", sourceID, "cause", err.Error())
		case errors.Is(err, credentialauthority.ErrSIWCPlanAccess):
			cause = "chatgpt_plan_permission_missing"
		case errors.Is(err, siwc.ErrIdentity):
			cause = "chatgpt_identity_failed"
		case errors.Is(err, credentialauthority.ErrSIWCSave):
			cause = "chatgpt_save_failed"
			slog.Default().Error("chatgpt session not saved", "module", "providerhost", "receipt", true, "source_id", sourceID, "cause", err.Error())
		case errors.Is(err, siwc.ErrDenied):
			cause = "chatgpt_signin_denied"
		case errors.Is(err, siwc.ErrExchange):
			cause = "chatgpt_exchange_failed"
		}
		return signInError(cause, "")
	}
	return nil
}

func signInError(cause, detail string) error {
	message := "Gormlin could not open the sign-in for this account."
	code := seam.CodeConfigConflict
	switch cause {
	case "chatgpt_signin_failed", "chatgpt_browser_failed",
		"chatgpt_signin_denied", "chatgpt_exchange_failed", "chatgpt_identity_failed", "chatgpt_plan_permission_missing":
		code = seam.CodeCredentialUnavailable
		message = "ChatGPT sign-in did not complete. Sign in with the selected account and allow plan access."
	case "chatgpt_signin_cancelled":
		code = seam.CodeCancelled
		message = "ChatGPT sign-in cancelled."
	case "chatgpt_signin_superseded":
		code = seam.CodeCredentialUnavailable
		message = "A newer ChatGPT sign-in was started, so this one ended."
	case "chatgpt_store_unavailable":
		code = seam.CodeCredentialUnavailable
		message = "Gormlin could not open its store for sign-ins on this computer. The reason is in Gormlin's log."
	case "chatgpt_save_failed":
		code = seam.CodeCredentialUnavailable
		message = "ChatGPT signed you in, but Gormlin could not save the sign-in on this computer. The reason is in Gormlin's log."
	case "account_signin_not_codex":
		message = "Choose a ChatGPT or Codex subscription account to sign in."
	case "account_signin_codex_unresolved":
		code = seam.CodeRouteUnavailable
		message = "The Codex program this account uses could not be found. Reinstall Codex or add the account again with the Codex you use. Its sign-in home is " + detail + "."
	case "account_signin_path_not_launchable":
		message = "This account's Codex path or sign-in home contains characters a terminal cannot be given safely. Its sign-in home is " + detail + "."
	case "account_signin_launch_failed":
		code = seam.CodeRouteUnavailable
		message = "Gormlin could not open a terminal. Run this yourself to sign in: " + detail
	}
	return seam.TypedError{Code: code, Phase: seam.PhaseValidation, Retryability: seam.RetryNever, Fallback: seam.FallbackNever,
		Resumption: seam.ResumptionNone, Presentation: seam.PresentationUserAction, Message: message, CauseType: seam.RefusalDependencyUnavailable,
		UnderlyingCause: seam.UnderlyingCause{Source: "provider-account-signin", Type: cause, Message: message}}
}
