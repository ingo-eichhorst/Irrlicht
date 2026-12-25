package copilotaccountapi

import "encoding/json"

// RedactUser re-marshals raw through the allowlist BuildSnapshot reads, so a
// field this package never learned to read cannot reach a committed fixture. A
// named payer becomes an empty object: that there was one, not who.
func RedactUser(raw []byte) ([]byte, error) {
	var u userJSON
	if err := json.Unmarshal(raw, &u); err != nil {
		return nil, ErrUnreadable
	}
	return json.MarshalIndent(u, "", "  ")
}
