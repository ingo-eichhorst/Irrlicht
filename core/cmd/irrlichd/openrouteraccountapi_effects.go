package main

import (
	"irrlicht/core/adapters/outbound/openrouteraccountapi"
	"irrlicht/core/adapters/outbound/routedkey"
	"irrlicht/core/application/services"
)

// openRouterAccountProvider is the OpenRouter prepaid-credits integration
// (issue #2009).
var openRouterAccountProvider = routedAccountProvider{
	key:          openrouteraccountapi.KeyProvider,
	permission:   openrouteraccountapi.Name,
	declaration:  openrouteraccountapi.PermissionDeclaration,
	destinations: openrouteraccountapi.Destinations(),
	newReader: func(read routedkey.EnvFileReader) (services.RoutedCredentialReader, error) {
		return routedkey.NewReader(openrouteraccountapi.KeyProvider, read)
	},
	newSweeper: services.NewOpenRouterAccountSweeper,
}
