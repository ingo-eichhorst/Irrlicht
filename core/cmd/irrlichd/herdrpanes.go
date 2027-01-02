package main

import (
	"time"

	"irrlicht/core/adapters/inbound/agents/processlifecycle"
	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// loadRefPrefixes reads which labels to take over from herdr panes (#2373). A
// list that cannot be read takes none over, and says so in the log.
func loadRefPrefixes(dir string, logger outbound.Logger) session.RefPrefixes {
	prefixes, err := filesystem.LoadRefPrefixes(dir)
	if err != nil {
		logger.LogError("pane-labels", "", "no labels are read, because the list of prefixes cannot be used: "+err.Error())
	}
	return prefixes
}

func newPaneLabelSweeper(prefixes session.RefPrefixes, detector *services.SessionDetector, repo outbound.SessionRepository, permService *services.PermissionService, logger outbound.Logger) *services.PaneLabelSweeper {
	return services.NewPaneLabelSweeper(services.PaneLabelSweeperDeps{
		Sessions: repo,
		Writer:   detector,
		Read:     processlifecycle.HerdrPaneTokens,
		Granted: func() bool {
			return permService.Granted(processlifecycle.HerdrName, processlifecycle.PermissionKeyPaneLabels)
		},
		Prefixes: prefixes,
		Log:      logger,
	})
}

// newPaneStateReporter builds the reporter of each session's state to its herdr
// pane, and lets it see the state changes of detector. Call it before the
// detector runs.
func newPaneStateReporter(detector *services.SessionDetector, repo outbound.SessionRepository, finished outbound.FinishedSubagentStore, push outbound.PushBroadcaster, permService *services.PermissionService, logger outbound.Logger) *services.PaneStateReporter {
	reporter := services.NewPaneStateReporter(services.PaneStateReporterDeps{
		Sessions:          repo,
		FinishedSubagents: finished,
		Push:              push,
		Write:             processlifecycle.ReportHerdrPaneTokens,
		Granted: func() bool {
			return permService.Granted(processlifecycle.HerdrName, processlifecycle.PermissionKeyPaneState)
		},
		Log: logger,
		Now: time.Now,
	})
	detector.SetTransitionObserver(reporter.ObserveTransition)
	return reporter
}
