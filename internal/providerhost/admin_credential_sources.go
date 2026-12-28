package providerhost

import (
	"context"
	"path/filepath"

	"github.com/jeffpierce/gormlin/internal/config"
	"github.com/jeffpierce/gormlin/internal/credentialauthority"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// annotateCredentialSources adds each reference's non-secret source summary to
// the topology: whether it reads an environment variable (and which name), a
// key Gormlin stores, or a sign-in file (and where). Codex sign-ins also get
// their sign-in state and payer notices (codex_signin_notice.go). It reads the
// durable source rows and login records; the only filesystem touch is whether
// a Codex sign-in file exists. No variable, token or provider is read. A
// failed read leaves the fields empty, which surfaces as "not known".
func (r *Resources) annotateCredentialSources(ctx context.Context, snapshot config.Snapshot, rows []seam.ProviderTopologyCredential) {
	if r == nil || r.Credentials == nil || len(rows) == 0 {
		return
	}
	summaries, err := sourceSummariesByID(ctx, r.Credentials)
	if err != nil {
		return
	}
	emails, err := r.SIWC.Emails()
	if err != nil {
		r.log.Warn("chatgpt sign-in emails not readable", "module", "providerhost", "effect", "Admin shows the accounts without their email", "cause", err.Error())
	}
	codex := []codexSignInRow{}
	for i := range rows {
		summary, ok := summaries[rows[i].SourceID]
		if !ok {
			continue
		}
		rows[i].SourceClass = seam.ProviderCredentialSourceClass(summary.Class)
		rows[i].SourceKind = summary.Kind
		rows[i].EnvironmentName = summary.EnvName
		rows[i].SignInEmail = emails[summary.SourceID]
		if summary.Class == credentialauthority.SourceClassSignInFile && filepath.IsAbs(summary.Path) {
			rows[i].SignInLocation = filepath.Dir(summary.Path)
			if at, err := signInAccessExpiry(summary.Kind, summary.Path); err != nil {
				rows[i].ExpiryCause = err.Error()
				r.logExpiry(rows[i].ID, summary.Kind, "unreadable", err)
			} else {
				rows[i].AccessExpiresAt = &at
			}
			if summary.Kind == credentialauthority.KindCodexVendorObserver {
				codex = append(codex, codexSignInRow{index: i, path: summary.Path})
			}
		}
	}
	annotateCodexSignIns(snapshot, rows, codex, r.codexLogins.entries())
}

func sourceSummariesByID(ctx context.Context, credentials *credentialauthority.Authority) (map[string]credentialauthority.SourceSummary, error) {
	list, err := credentials.ReadSourceSummaries(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]credentialauthority.SourceSummary, len(list))
	for _, item := range list {
		out[item.SourceID] = item
	}
	return out, nil
}
