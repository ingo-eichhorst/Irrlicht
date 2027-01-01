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
	for _, award := range d.planUsage.Observe(state, account) {
		if other, _ := d.repo.Load(award.SessionID); other != nil {
			d.storePlanUsage(other, award.Usage)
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
// UpdatedAt stays: a share is not session activity. The caller holds the
// session-state lock.
func (d *SessionDetector) storePlanUsage(state *session.SessionState, usage session.PlanUsage) {
	state.PlanUsage = &usage
	if err := d.repo.Save(state); err != nil {
		d.log.LogError(logComponentSessionDetector, state.SessionID,
			fmt.Sprintf("failed to save plan usage: %v", err))
		return
	}
	d.recordCost(state)
	d.broadcast(outbound.PushTypeUpdated, state)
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
	states, err := d.repo.ListAll()
	if err != nil {
		return err
	}
	for _, listed := range states {
		if listed.PlanUsage.Account() != account {
			continue
		}
		d.pidMgr.WithSessionStateLock(func() {
			state, _ := d.repo.Load(listed.SessionID)
			if state != nil && state.PlanUsage != nil {
				d.storePlanUsage(state, d.planUsage.Price(*state.PlanUsage))
			}
		})
	}
	return nil
}
