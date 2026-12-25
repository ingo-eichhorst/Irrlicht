package main

import (
	"irrlicht/core/adapters/outbound/minimaxaccountapi"
	"irrlicht/core/adapters/outbound/routedkey"
	"irrlicht/core/application/services"
)

// minimaxAccountProvider is the MiniMax coding-plan integration (issue #2010):
// one provider and one consent row over two regions.
var minimaxAccountProvider = routedAccountProvider{
	key:          minimaxaccountapi.KeyProvider,
	permission:   minimaxaccountapi.Name,
	declaration:  minimaxaccountapi.PermissionDeclaration,
	destinations: minimaxaccountapi.Destinations(),
	newReader: func(read routedkey.EnvFileReader) (services.RoutedCredentialReader, error) {
		return routedkey.NewReader(minimaxaccountapi.KeyProvider, read)
	},
	newSweeper: services.NewMinimaxAccountSweeper,
}
