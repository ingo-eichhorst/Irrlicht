package gastown

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"time"
)

// defaultFetchTimeout bounds each gt CLI subprocess call in production.
const defaultFetchTimeout = 5 * time.Second

// jsonFlag requests machine-readable output from gt CLI subcommands.
const jsonFlag = "--json"

// --- gt CLI helpers ----------------------------------------------------------

// gtCommand creates an exec.Cmd that runs from GT_ROOT so the gt CLI
// can find its workspace context.
func (p *poller) gtCommand(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, p.gtBin, args...)
	cmd.Dir = p.collector.Root()
	return cmd
}

// noteFetchTimeout logs a gt fetch timeout exactly once per consecutive-timeout
// streak so a wedged gt binary can't spam the log every tick (#625). fetch names
// the timed-out call (e.g. "rig list") and fellBackTo describes the degraded
// result it composed instead ("cached rigs" / "empty"). A non-timeout error
// (bad JSON, gt missing) clears the streak via clearFetchTimeout so the next
// genuine timeout logs again.
func (p *poller) noteFetchTimeout(fetch, fellBackTo string) {
	if p.logger == nil {
		return
	}
	p.timeoutMu.Lock()
	already := p.timingOut[fetch]
	p.timingOut[fetch] = true
	p.timeoutMu.Unlock()
	if already {
		return
	}
	p.logger.LogError("gastown-poller", "",
		"gt "+fetch+" timed out after "+p.fetchTimeout.String()+
			"; falling back to "+fellBackTo+" state (rig/polecat counts may be stale)")
}

// clearFetchTimeout resets a fetch's timeout streak after a non-timeout outcome
// (success or a non-deadline error) so a later timeout is logged afresh.
func (p *poller) clearFetchTimeout(fetch string) {
	p.timeoutMu.Lock()
	delete(p.timingOut, fetch)
	p.timeoutMu.Unlock()
}

// recordFetch inspects a failed gt fetch: on a deadline timeout it logs the
// degraded fallback (rate-limited per streak); otherwise it clears the streak.
func (p *poller) recordFetch(ctx context.Context, fetch, fellBackTo string) {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		p.noteFetchTimeout(fetch, fellBackTo)
		return
	}
	p.clearFetchTimeout(fetch)
}

func (p *poller) fetchRigs(ctx context.Context) []rigState {
	ctx, cancel := context.WithTimeout(ctx, p.fetchTimeout)
	defer cancel()

	out, err := p.gtCommand(ctx, "rig", "list", jsonFlag).Output()
	if err != nil {
		// Fallback to collector's cached rigs from rigs.json.
		p.recordFetch(ctx, "rig list", "cached rigs.json")
		return p.collector.Rigs()
	}
	p.clearFetchTimeout("rig list")
	var rigs []rigState
	if err := json.Unmarshal(out, &rigs); err != nil {
		return p.collector.Rigs()
	}
	return rigs
}

func (p *poller) fetchPolecats(ctx context.Context) []polecatState {
	ctx, cancel := context.WithTimeout(ctx, p.fetchTimeout)
	defer cancel()

	out, err := p.gtCommand(ctx, "polecat", "list", "--all", jsonFlag).Output()
	if err != nil {
		p.recordFetch(ctx, "polecat list", "empty")
		return nil
	}
	p.clearFetchTimeout("polecat list")
	var polecats []polecatState
	if err := json.Unmarshal(out, &polecats); err != nil {
		return nil
	}
	return polecats
}

func (p *poller) fetchDogs(ctx context.Context) []dogState {
	ctx, cancel := context.WithTimeout(ctx, p.fetchTimeout)
	defer cancel()

	out, err := p.gtCommand(ctx, "dog", "list", jsonFlag).Output()
	if err != nil {
		p.recordFetch(ctx, "dog list", "empty")
		return nil
	}
	p.clearFetchTimeout("dog list")
	var dogs []dogState
	if err := json.Unmarshal(out, &dogs); err != nil {
		return nil
	}
	return dogs
}

func (p *poller) fetchBootStatus(ctx context.Context) *bootStatus {
	ctx, cancel := context.WithTimeout(ctx, p.fetchTimeout)
	defer cancel()

	out, err := p.gtCommand(ctx, "boot", "status", jsonFlag).Output()
	if err != nil {
		p.recordFetch(ctx, "boot status", "empty")
		return nil
	}
	p.clearFetchTimeout("boot status")
	var boot bootStatus
	if err := json.Unmarshal(out, &boot); err != nil {
		return nil
	}
	return &boot
}
