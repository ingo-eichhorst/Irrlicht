package openrouteraccountapi

import "encoding/json"

// RedactKeyResponse and RedactCreditsResponse are the only shapes a captured
// OpenRouter response may be written to disk in. Each re-marshals an
// allowlist of amounts and flags; the live-probe test calls them before any
// byte reaches a file.
//
// /key's label is a shortened form of the key in the documented example, and
// its other identifying fields name a person, an organization or a workspace. None is
// on the list, and a value on the list is kept only when it is a number, a
// boolean or null, so a string cannot arrive under an allowed name.

// RedactKeyResponse keeps the amounts of a /key response.
func RedactKeyResponse(raw []byte) ([]byte, error) {
	var resp struct {
		Data struct {
			Limit              scalar         `json:"limit,omitempty"`
			LimitRemaining     scalar         `json:"limit_remaining,omitempty"`
			Usage              scalar         `json:"usage,omitempty"`
			ByokUsage          scalar         `json:"byok_usage,omitempty"`
			IncludeByokInLimit scalar         `json:"include_byok_in_limit,omitempty"`
			IsManagementKey    scalar         `json:"is_management_key,omitempty"`
			EffectiveBudget    redactedBudget `json:"effective_budget,omitempty"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, ErrUnreadableKey
	}
	return json.MarshalIndent(resp, "", "  ")
}

// RedactCreditsResponse keeps the amounts of a /credits response, the two
// grant totals included: whether total_credits contains them is a question a
// probe could answer.
func RedactCreditsResponse(raw []byte) ([]byte, error) {
	var resp struct {
		Data struct {
			TotalCredits scalar `json:"total_credits,omitempty"`
			TotalUsage   scalar `json:"total_usage,omitempty"`
			GrantCredits scalar `json:"grant_credits,omitempty"`
			GrantUsage   scalar `json:"grant_usage,omitempty"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, ErrUnreadableCredits
	}
	return json.MarshalIndent(resp, "", "  ")
}

// redactedBudget keeps a budget's scope and remainder, or its null.
type redactedBudget json.RawMessage

func (b redactedBudget) MarshalJSON() ([]byte, error) { return b, nil }

func (b *redactedBudget) UnmarshalJSON(raw []byte) error {
	*b = nil
	var kept *struct {
		Scope        knownScope `json:"scope,omitempty"`
		RemainingUSD scalar     `json:"remaining_usd,omitempty"`
	}
	if json.Unmarshal(raw, &kept) != nil {
		return nil
	}
	out, err := json.Marshal(kept)
	*b = out
	return err
}

// scalar keeps a number, a boolean or a null as it was sent, and drops a
// string, an object or an array. An absent field stays absent.
type scalar json.RawMessage

func (s scalar) MarshalJSON() ([]byte, error) { return s, nil }

func (s *scalar) UnmarshalJSON(raw []byte) error {
	*s = nil
	switch raw[0] {
	case '"', '{', '[':
	default:
		*s = append(scalar(nil), raw...)
	}
	return nil
}

// knownScope keeps a documented budget scope and replaces any other value.
type knownScope string

func (s *knownScope) UnmarshalJSON(raw []byte) error {
	*s = "undocumented"
	var v string
	if json.Unmarshal(raw, &v) != nil {
		return nil
	}
	switch v {
	case "workspace_default_member", "workspace_default_key", "member", "api_key", "workspace", scopeKeyLimit:
		*s = knownScope(v)
	}
	return nil
}
