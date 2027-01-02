package outbound

// NumbersOnlyFolders answers, for a directory, whether the user listed it or a
// folder above it as numbers-only (#2372).
type NumbersOnlyFolders interface {
	// Judge returns one of the session.NumbersOnly* reasons, or "" when dir is
	// known to be in no listed folder. A directory that cannot be judged is
	// answered with a reason too, never with "".
	Judge(dir string) string
}

// LedgerTextKeeper is a MetricsCollector that persists the text of a
// conversation beside its numbers, and can be told not to. It is separate from
// MetricsCollector because only a collector with a store of its own has
// anything to do here.
type LedgerTextKeeper interface {
	// KeepLedgerText says whether the transcript's stored state may hold
	// text. A collector built for numbers-only folders stores none until this
	// has said yes.
	KeepLedgerText(transcriptPath string, keep bool)
}
