package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"

	"irrlicht/core/adapters/outbound/httputil"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// planPricesResponse is the body of GET and PUT /api/v1/plan-prices (#2369).
type planPricesResponse struct {
	Accounts []services.PlanPriceInfo `json:"accounts"`
}

// planPriceRequest sets one account's monthly price, or removes it with null.
// The price is a RawMessage so that a request without the field is refused
// instead of read as a removal.
type planPriceRequest struct {
	session.PlanAccount
	MonthlyUSD json.RawMessage `json:"monthly_usd"`
}

// planPriceSetter is the SessionDetector's half of a price change.
type planPriceSetter interface {
	SetPlanPrice(account session.PlanAccount, usd *float64) error
}

// maxPlanPriceBody is far above any real request.
const maxPlanPriceBody = 4 << 10

// registerPlanPriceRoutes serves the subscription prices. onChange runs after
// each change.
func registerPlanPriceRoutes(mux *http.ServeMux, plans *services.PlanUsageTracker, prices planPriceSetter, onChange func(), logger outbound.Logger) {
	writePrices := func(w http.ResponseWriter) {
		w.Header().Set(headerContentType, contentTypeJSON)
		_ = json.NewEncoder(w).Encode(planPricesResponse{Accounts: plans.Prices()})
	}
	mux.HandleFunc("GET /api/v1/plan-prices", func(w http.ResponseWriter, _ *http.Request) { writePrices(w) })
	// localhostOnly: a price is a setting of this machine's user.
	mux.HandleFunc("PUT /api/v1/plan-prices", localhostOnly(func(w http.ResponseWriter, r *http.Request) {
		if httputil.IsCrossOriginBrowserRequest(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		var req planPriceRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxPlanPriceBody)).Decode(&req); err != nil {
			http.Error(w, "invalid JSON body", http.StatusBadRequest)
			return
		}
		usd, ok := parsePlanPrice(req.MonthlyUSD)
		if !ok {
			http.Error(w, "monthly_usd must be a number above 0, or null to remove the price", http.StatusBadRequest)
			return
		}
		err := prices.SetPlanPrice(req.PlanAccount, usd)
		if errors.Is(err, services.ErrUnknownPlanAccount) {
			http.Error(w, "unknown account", http.StatusNotFound)
			return
		}
		if err != nil {
			logger.LogError("plan-prices", "", err.Error())
			http.Error(w, errInternalErrorMsg, http.StatusInternalServerError)
			return
		}
		onChange()
		writePrices(w)
	}))
}

// parsePlanPrice reads monthly_usd: a valid price, or nil for null. ok is
// false for anything else, a missing field included.
func parsePlanPrice(raw json.RawMessage) (usd *float64, ok bool) {
	if bytes.Equal(raw, []byte("null")) {
		return nil, true
	}
	var v float64
	if err := json.Unmarshal(raw, &v); err != nil || !session.ValidPlanPrice(v) {
		return nil, false
	}
	return &v, true
}
