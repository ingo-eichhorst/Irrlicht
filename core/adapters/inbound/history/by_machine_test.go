package history

import (
	"math"
	"net/http"
	"net/http/httptest"
	"testing"

	"irrlicht/core/ports/outbound"
)

// TestByMachineSaysThatItCannotAnswer: an empty answer with status 200 would
// read as "no machine has any history".
func TestByMachineSaysThatItCannotAnswer(t *testing.T) {
	h := ByMachine(func(*http.Request, outbound.SeriesQuery) ([]Machine, error) {
		return []Machine{{DaemonID: "d", Totals: map[string]float64{"p": math.Inf(1)}}}, nil
	})
	rr := httptest.NewRecorder()
	h(rr, httptest.NewRequest(http.MethodGet, "/api/v1/history?by_machine=1", nil))
	if rr.Code != http.StatusInternalServerError || rr.Body.Len() == 0 {
		t.Errorf("status %d with %q, want 500 and a text", rr.Code, rr.Body)
	}
}
