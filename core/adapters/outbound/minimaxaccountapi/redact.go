package minimaxaccountapi

import "encoding/json"

// undocumented replaces a string the page does not document, in a captured
// fixture. It keeps the evidence that something else was there without
// keeping what it said.
const undocumented = "undocumented"

// RedactQuotaResponse re-marshals raw through the allowlist Parse reads
// (quotaResponse). Its three kinds of string are free text to a decoder, so a
// pool name other than the documented one, and a percentage that is not one,
// are replaced as well: neither may carry an account or a key into a fixture.
// The live-probe program calls it before any byte reaches disk.
func RedactQuotaResponse(raw []byte) ([]byte, error) {
	var resp quotaResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, ErrUnreadable
	}
	for i := range resp.ModelRemains {
		p := &resp.ModelRemains[i]
		if p.ModelName != planPool && p.ModelName != "" {
			p.ModelName = undocumented
		}
		for _, s := range []*string{p.IntervalUsed, p.IntervalTotal, p.WeeklyUsed, p.WeeklyTotal} {
			if s != nil && !percentRE.MatchString(*s) {
				*s = undocumented
			}
		}
	}
	return json.MarshalIndent(resp, "", "  ")
}
