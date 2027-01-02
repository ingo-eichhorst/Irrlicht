package main

import (
	"fmt"
	"os"

	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/adapters/outbound/metrics"
	"irrlicht/core/application/services"
	"irrlicht/core/ports/outbound"
)

// initNumbersOnly reads the numbers-only folders (#2372) and cleans what is
// stored of the sessions in them. Call it before anything that serves or sends
// a session exists. The gate is nil when no folder is listed. An unreadable
// list is also returned as a fault for the clients, because it turns every
// session numbers-only.
func initNumbersOnly(logger outbound.Logger, repo *filesystem.SessionRepository) (*services.NumbersOnlyGate, []services.DaemonError) {
	gate, err := loadNumbersOnlyGate(repo, func(folder string) {
		logger.LogError("numbers-only", "", fmt.Sprintf("listed folder not found, check its path: %s", folder))
	})
	services.SettleStoredSessions(gate, repo, metrics.DropLedgerText, logger)
	if err == nil {
		return gate, nil
	}
	logger.LogError("numbers-only", "", fmt.Sprintf("settings not read, every session keeps numbers only: %v", err))
	return gate, []services.DaemonError{services.PrivacySettingsFault(err)}
}

// loadNumbersOnlyGate reads the list and changes nothing, for --diagnose, which
// must not write. missing is called for each listed folder that is not there.
func loadNumbersOnlyGate(repo *filesystem.SessionRepository, missing func(folder string)) (*services.NumbersOnlyGate, error) {
	home, _ := os.UserHomeDir()
	folders, err := filesystem.LoadNumbersOnlyFolders(dataDir(home), home)
	if folders == nil {
		return nil, err
	}
	for _, folder := range folders.Missing() {
		missing(folder)
	}
	return services.NewNumbersOnlyGate(folders, repo), err
}
