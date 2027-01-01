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
	for _, award := range d.planUsage.Observe(state, d.enricher.binder.PlanAccountOf(state)) {
		if other, _ := d.repo.Load(award.SessionID); other != nil {
			d.storePlanUsage(other, award.Usage)
		} else if d.costTracker != nil {
			if err := d.costTracker.RecordPlanUsage(award.SessionID, award.Usage); err != nil {
				d.log.LogError("cost-tracker", award.SessionID, err.Error())
			}
		}
	}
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
