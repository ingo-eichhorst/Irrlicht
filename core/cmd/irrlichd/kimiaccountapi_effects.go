package main

import (
	"irrlicht/core/adapters/outbound/kimiaccountapi"
	"irrlicht/core/adapters/outbound/routedkey"
	"irrlicht/core/application/services"
)

// kimiAccountProvider is the Kimi Code plan integration (issue #2367): one provider
// and one consent row over two hosts.
var kimiAccountProvider = routedAccountProvider{
	key:          kimiaccountapi.KeyProvider,
	permission:   kimiaccountapi.Name,
	declaration:  kimiaccountapi.PermissionDeclaration,
	destinations: kimiaccountapi.Destinations(),
	newReader: func(read routedkey.EnvFileReader) (services.RoutedCredentialReader, error) {
		return routedkey.NewReader(kimiaccountapi.KeyProvider, read)
	},
	newSweeper: services.NewKimiAccountSweeper,
}
