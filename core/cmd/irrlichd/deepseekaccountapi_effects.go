package main

import (
	"irrlicht/core/adapters/outbound/deepseekaccountapi"
	"irrlicht/core/adapters/outbound/routedkey"
	"irrlicht/core/application/services"
	"irrlicht/core/ports/outbound"
)

// deepSeekAccountProvider is the DeepSeek prepaid-balance integration (issue
// #2009).
var deepSeekAccountProvider = routedAccountProvider{
	key:          deepseekaccountapi.KeyProvider,
	permission:   deepseekaccountapi.Name,
	destinations: []outbound.FixedDestination{deepseekaccountapi.Destination()},
	newReader: func(read routedkey.EnvFileReader) (services.RoutedCredentialReader, error) {
		return routedkey.NewReader(deepseekaccountapi.KeyProvider, read)
	},
	newSweeper: services.NewDeepSeekAccountSweeper,
}

func deepSeekAccountAPIEffects(logger outbound.Logger, poller *services.AccountPoller) routedAccountAPI {
	return routedAccountAPIEffects(deepSeekAccountProvider, logger, poller)
}
