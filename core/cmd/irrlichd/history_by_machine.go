package main

import (
	"errors"
	"net/http"

	"irrlicht/core/adapters/inbound/history"
	"irrlicht/core/adapters/outbound/relay"
	"irrlicht/core/ports/outbound"
)

// historyByMachine answers a history request with by_machine=1 in the relay's
// form, with this machine as the only one (#2385). A client puts it beside a
// relay's answer and counts this machine once, by its id. Self tells it that a
// daemon answers, and not a relay that serves the client's page. Every other
// request goes to next.
func historyByMachine(tracker outbound.CostTracker, id relay.Identity, next http.HandlerFunc) http.HandlerFunc {
	byMachine := history.ByMachine(func(_ *http.Request, query outbound.SeriesQuery) ([]history.Machine, error) {
		if tracker == nil {
			// Without by_machine this is an empty chart. Here it would say
			// that the machine is included.
			return nil, errors.New("no cost tracker")
		}
		series, err := tracker.CostSeries(query)
		if err != nil {
			return nil, err
		}
		m := history.Machine{DaemonID: id.DaemonID, DaemonLabel: id.DaemonLabel, Self: true}
		m.SetValues(series)
		return []history.Machine{m}, nil
	})
	return func(w http.ResponseWriter, r *http.Request) {
		if history.AsksByMachine(r) {
			byMachine(w, r)
			return
		}
		next(w, r)
	}
}
