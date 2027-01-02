package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"irrlicht/core/adapters/inbound/agents/codex"
	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/adapters/outbound/metrics"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/session"
	"irrlicht/core/pkg/tailer"
	"irrlicht/core/ports/outbound"
)

const logComponentQuotaLog = "quota-log"

// codexPastCheckInterval is how soon after a grant the past of Codex is read.
const codexPastCheckInterval = time.Minute

// initQuotaLog opens the log of quota readings (#2378), which keeps them as
// long as the cost log keeps its rows. It returns nil, which stores nothing,
// when there is no place for it.
func initQuotaLog(logger outbound.Logger) *filesystem.QuotaLog {
	dir := stateStoreDir(filesystem.QuotaDirName)
	var err error
	if dir == "" {
		dir, err = filesystem.DefaultQuotaDir()
	}
	var log *filesystem.QuotaLog
	if err == nil {
		log, err = filesystem.OpenQuotaLog(dir, costRetentionDays, time.Now())
	}
	if err != nil {
		logger.LogError("startup", "", fmt.Sprintf("quota log: %v", err))
	}
	return log
}

// quotaSource is where quota readings come from.
type quotaSource interface {
	SetQuotaRecorder(services.QuotaRecorder)
}

// connectQuotaReaders hands the readings of the account polls and of the
// sessions to log, which reports the ones it cannot store, and to usage (#2374).
// A nil log gets none.
func connectQuotaReaders(log *filesystem.QuotaLog, usage services.QuotaRecorder, logger outbound.Logger, polls, sessions quotaSource) {
	record := func(snap *session.RateLimitSnapshot) {
		usage(snap)
		if log == nil {
			return
		}
		if err := log.Record(snap); err != nil {
			logger.LogError(logComponentQuotaLog, "", err.Error())
		}
	}
	polls.SetQuotaRecorder(record)
	sessions.SetQuotaRecorder(record)
}

// fillInCodexPast adds the quota readings in the Codex session files from
// before log began, once and only while granted says yes. It waits for a grant,
// but tries a failed read again only at the next start of the daemon: each try
// reads every session file.
func fillInCodexPast(ctx context.Context, log *filesystem.QuotaLog, granted func() bool, logger outbound.Logger, interval time.Duration) {
	from := log.Since().AddDate(0, 0, -costRetentionDays)
	for !log.CodexPastDone() {
		n, err := log.FillInCodexPast(func(found func(*session.RateLimitSnapshot)) error {
			return codex.ReadLimitHistory(ctx, granted, from, func(s *tailer.RateLimitSnapshot) { found(metrics.RateLimitToDomain(s)) })
		})
		switch {
		case ctx.Err() != nil:
			return
		case err == nil:
			logger.LogInfo(logComponentQuotaLog, "", fmt.Sprintf("stored %d quota readings from earlier Codex sessions", n))
			return
		case !errors.Is(err, codex.ErrHistoryNotGranted):
			logger.LogError(logComponentQuotaLog, "", fmt.Sprintf("reading the quota of earlier Codex sessions: %v", err))
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}
