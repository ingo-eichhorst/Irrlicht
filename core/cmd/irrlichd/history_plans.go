package main

import (
	"net/http"
	"time"

	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// chartPlans is the past use of every subscription (#2378).
const chartPlans = "plans"

// historyPlansResponse is the chart=plans payload. It is not a time series: each
// subscription has the windows and gaps of its own.
type historyPlansResponse struct {
	Range string `json:"range"`
	Chart string `json:"chart"`
	Start int64  `json:"start"`
	End   int64  `json:"end"`
	// RecordingSince is when Irrlicht began to store the readings, 0 when it
	// stores none.
	RecordingSince int64                 `json:"recording_since"`
	Subscriptions  []session.PlanHistory `json:"subscriptions"`
}

// historyPlans answers a history request for chart=plans and hands every other
// one to next. Group, forecast, scope and filters mean nothing to this chart, so
// it does not read them; only ?ref= is refused, as for every chart without
// labels (#2373). log is nil when there is no place to store readings.
func historyPlans(log *filesystem.QuotaLog, logger outbound.Logger, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("chart") != chartPlans {
			next(w, r)
			return
		}
		if _, ok := historyRefFilter(w, r.URL.Query(), chartPlans); !ok {
			return
		}
		rangeKey, start, end, _, ok := resolveHistoryWindow(w, r.URL.Query(), chartPlans)
		if !ok {
			return
		}
		resp := historyPlansResponse{Range: rangeKey, Chart: chartPlans, Start: start, End: end, Subscriptions: []session.PlanHistory{}}
		if log != nil {
			readings, err := log.Readings()
			if err != nil {
				logger.LogError(logComponentQuotaLog, "", err.Error())
				http.Error(w, errInternalErrorMsg, http.StatusInternalServerError)
				return
			}
			resp.RecordingSince = log.Since().Unix()
			resp.Subscriptions = session.PlanHistories(readings, start, end, time.Now())
		}
		writeHistoryJSON(w, resp)
	}
}
