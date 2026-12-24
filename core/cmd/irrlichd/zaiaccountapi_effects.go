package main

import (
	"irrlicht/core/adapters/outbound/routedkey"
	"irrlicht/core/adapters/outbound/zaiaccountapi"
	"irrlicht/core/application/services"
	"irrlicht/core/ports/outbound"
)

// zaiAccountProvider is the Z.ai quota integration (issue #2010).
var zaiAccountProvider = routedAccountProvider{
	key:          zaiaccountapi.KeyProvider,
	permission:   zaiaccountapi.Name,
	destinations: []outbound.FixedDestination{zaiaccountapi.Destination()},
	newReader: func(read routedkey.EnvFileReader) (services.RoutedCredentialReader, error) {
		return zaiaccountapi.NewCredentialReader(read)
	},
	newSweeper: services.NewZaiAccountSweeper,
}

func zaiAccountAPIEffects(logger outbound.Logger, poller *services.AccountPoller) routedAccountAPI {
	return routedAccountAPIEffects(zaiAccountProvider, logger, poller)
}

func newZaiAccountAPI(poller *services.AccountPoller, transport outbound.AccountQuotaTransport, credentials services.ZaiCredentialReader) routedAccountAPI {
	return newRoutedAccountAPI(zaiAccountProvider, poller, transport, credentials)
}
