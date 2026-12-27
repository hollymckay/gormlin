package providerhost

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/config"
	"github.com/jeffpierce/gormlin/internal/credentialauthority"
)

// accountLabels reads the name the person gave an account in Admin >
// Providers. It is asked only when a problem is about to be put on the page.
func accountLabels(authority *config.Authority) credentialauthority.AccountLabels {
	return func(accountID string) string {
		snapshot, err := authority.Read(context.Background())
		if err != nil || snapshot.Config.Providers == nil {
			return ""
		}
		for _, account := range snapshot.Config.Providers.Desired.Accounts {
			if account.ID == accountID {
				return account.Label
			}
		}
		return ""
	}
}
