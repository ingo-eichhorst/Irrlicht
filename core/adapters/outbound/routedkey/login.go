package routedkey

import (
	"net/url"
	"path"
	"strings"
)

// LoginFileReader returns the login that an agent has stored in a file of its
// own for provider (Provider.ID), and every address that the agent's
// configuration gives for that provider, none when it gives none.
// transcriptPath is the session's. Its error is a fixed reason that names
// nothing from a file, because it is logged. The daemon's wiring injects it
// (pi.PlanLogin), so that this outbound package does not import an inbound one.
type LoginFileReader func(transcriptPath, provider string) (login string, addresses []string, err error)

// ReasonLoginMovedPrefix plus Provider.ID: the agent sends this provider's
// requests to an address that is not the plan's, so its login may belong to
// someone else, or its usage be paid for in another way.
const ReasonLoginMovedPrefix = "login-is-used-at-an-address-that-is-not-the-plan-of-"

// ReadLogin returns the login that read finds for the session at transcriptPath.
// The fingerprint is the one that Read gives the same key, so that one key is
// one poll, wherever it is stored. The caller checks the permission before
// calling.
//
// The login is refused when the agent's configuration names any address that is
// not the plan's own (Provider.PlanPaths on Host). Otherwise it is for Host: a
// region has logins of its own, and an agent names it as another address.
func (r *Reader) ReadLogin(read LoginFileReader, transcriptPath string) (Credential, error) {
	login, addresses, err := read(transcriptPath, r.provider.ID)
	if err != nil {
		return r.unavailable(err.Error())
	}
	for _, address := range addresses {
		if !r.provider.servesPlan(address) {
			return r.unavailable(ReasonLoginMovedPrefix + r.provider.ID)
		}
	}
	return r.credential(login, strings.ToLower(r.provider.Host))
}

// servesPlan reports whether address is https on Host itself, below one of
// PlanPaths.
func (p Provider) servesPlan(address string) bool {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "https" || p.Host == "" || !strings.EqualFold(u.Hostname(), p.Host) || (u.Port() != "" && u.Port() != "443") {
		return false
	}
	below := path.Clean("/"+u.Path) + "/"
	for _, plan := range p.PlanPaths {
		if strings.HasPrefix(below, plan) {
			return true
		}
	}
	return false
}
