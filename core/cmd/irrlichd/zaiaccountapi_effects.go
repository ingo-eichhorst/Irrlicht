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
	declaration:  zaiaccountapi.PermissionDeclaration,
	destinations: []outbound.FixedDestination{zaiaccountapi.Destination()},
	newReader: func(read routedkey.EnvFileReader) (*routedkey.Reader, error) {
		return routedkey.NewReader(zaiaccountapi.KeyProvider, read)
	},
	newSweeper: services.NewZaiAccountSweeper,
	logins:     []routedAccountLogin{piAccountLogin(zaiaccountapi.NamePi, zaiaccountapi.PiPermissionDeclaration)},
}
