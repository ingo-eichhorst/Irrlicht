package services

import (
	"fmt"

	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// trackPlanUsage puts state's share of its subscription on it, and stores the
// shares the same reading gave to other sessions (issue #2369). It runs right
// before state is saved, when state has the pass's cost, quota reading and
// account. The caller holds the session-state lock and saves state.
func (d *SessionDetector) trackPlanUsage(state *session.SessionState) {
	if d.planUsage == nil {
		return
	}
	var parent *session.SessionState
	if state.ParentSessionID != "" {
		parent, _ = d.repo.Load(state.ParentSessionID)
	}
	account := d.enricher.binder.PlanAccountOf(state, parent)
	if state.PlanUsage == nil && apiCostOf(state) > 0 && !d.planUsage.Knows(state.SessionID) {
		d.beginPlanUsage(state, account)
	}
	awards := d.planUsage.Observe(state, account)
	var all []*session.SessionState
	if len(awards) > 0 {
		all, _ = d.repo.ListAll() // without a list the subagent badge waits for the next push
	}
	for _, award := range awards {
		if other, _ := d.repo.Load(award.SessionID); other != nil {
			d.storePlanUsage(other, award.Usage, all)
		} else if d.costTracker != nil {
			if err := d.costTracker.RecordPlanUsage(award.SessionID, award.Usage); err != nil {
				d.log.LogError("cost-tracker", award.SessionID, err.Error())
			}
		}
	}
}

// beginPlanUsage takes in a session that is first seen with a cost: a new one
// whose first turn is already written, or an old one that is continued. What
// the old one used before the daemon was restarted is in the cost log.
func (d *SessionDetector) beginPlanUsage(state *session.SessionState, account session.PlanAccount) {
	if !d.enricher.binder.Reads(state.Adapter) {
		return // its sessions never have a share
	}
	if d.planUsage.BeginNew(state.SessionID, account, d.enricher.binder.SessionStart(state)) || d.costTracker == nil {
		return
	}
	usage, err := d.costTracker.PlanUsageOf(state)
	if err != nil {
		d.log.LogError("cost-tracker", state.SessionID, err.Error())
		return
	}
	state.PlanUsage = usage
}

// storePlanUsage saves usage on a stored session and tells the clients.
// UpdatedAt stays: a share is not session activity. all is the whole store,
// read under the same hold of the session-state lock, which the caller has: a
// save empties the store's cache, so a listing per session would read it all
// again each time. A share changes nothing in a parent's row, so none is pushed.
func (d *SessionDetector) storePlanUsage(state *session.SessionState, usage session.PlanUsage, all []*session.SessionState) {
	state.PlanUsage = &usage
	if err := d.repo.Save(state); err != nil {
		d.log.LogError(logComponentSessionDetector, state.SessionID,
			fmt.Sprintf("failed to save plan usage: %v", err))
		return
	}
	d.recordCost(state)
	if d.broadcaster != nil {
		d.summarizeSubagents(state, all)
		d.broadcaster.Broadcast(outbound.PushMessage{Type: outbound.PushTypeUpdated, Session: state})
	}
}

// SetPlanPrice sets or removes (usd nil) the monthly price of a subscription
// and prices its stored sessions anew.
func (d *SessionDetector) SetPlanPrice(account session.PlanAccount, usd *float64) error {
	if d.planUsage == nil {
		return ErrUnknownPlanAccount
	}
	if err := d.planUsage.SetPrice(account, usd); err != nil {
		return err
	}
	var err error
	d.pidMgr.WithSessionStateLock(func() {
		var states []*session.SessionState
		states, err = d.repo.ListAll()
		for _, state := range states {
			if state.PlanUsage.Account() == account {
				d.storePlanUsage(state, d.planUsage.Price(*state.PlanUsage), states)
			}
		}
	})
	return err
}
