// Package connect holds the providers of the connected accounts of the app (ADR 0049).
//
// An admin of a tenant connects an outside account of the tenant on the page
// /settings/connections. The kit keeps the tokens of each connection, sealed
// with the data keys, and refreshes them. The API process builds the service
// from Providers. A worker that needs a token builds it from the same function.
//
// Read docs/build/connected-accounts.md for the rules: the variables of each
// provider, the fake server of dev, the removal, and the tests.
package connect

import (
	"github.com/stopyellingatme/spinup/kit/config"
	kitconnect "github.com/stopyellingatme/spinup/kit/x/connect"
)

// Providers returns the providers of the app. A new app has no provider, so
// spinup doctor warns until the list holds one.
//
// A provider that follows the standards is a kitconnect.Generic. Its client ID
// and its client secret come from CONNECT_<NAME>_CLIENT_ID and
// CONNECT_<NAME>_CLIENT_SECRET. When no client ID is set, NewGeneric returns
// kitconnect.ErrNotConfigured. Leave such a provider out, so the app starts
// and the page does not show it.
//
//	var providers []kitconnect.Provider
//	env, err := kitconnect.LoadEnv("calendar")
//	if err != nil {
//		return nil, err
//	}
//	calendar, err := kitconnect.NewGeneric(cfg, kitconnect.GenericOptions{
//		Name:          "calendar",
//		Env:           env,
//		AuthorizeURL:  "https://auth.example.com/authorize",
//		TokenURL:      "https://auth.example.com/token",
//		RevokeURL:     "https://auth.example.com/revoke",
//		Scopes:        []string{"read"},
//		ClientAuth:    kitconnect.AuthBasic,
//		IdentityURL:   "https://api.example.com/userinfo",
//		IdentityID:    "sub",
//		IdentityLabel: "email",
//	})
//	switch {
//	case errors.Is(err, kitconnect.ErrNotConfigured):
//		slog.Warn("connect: calendar is not configured. Try: set CONNECT_CALENDAR_CLIENT_ID and CONNECT_CALENDAR_CLIENT_SECRET.")
//	case err != nil:
//		return nil, err
//	default:
//		providers = append(providers, calendar)
//	}
//	return providers, nil
func Providers(cfg config.Base) ([]kitconnect.Provider, error) {
	_ = cfg // Pass cfg to kitconnect.NewGeneric when you declare a provider.
	return []kitconnect.Provider{}, nil
}
