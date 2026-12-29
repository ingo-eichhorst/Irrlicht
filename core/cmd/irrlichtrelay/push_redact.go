package main

import (
	"errors"
	"net/url"
	"strconv"
	"strings"
)

// sendFailureReason renders a failed send for the log and the delivery-health
// detail — the only two places a send error is ever formatted, so the
// redaction below covers both exits at once.
//
// The endpoint's PATH is the subscription's capability secret (RFC 8030
// §8.3) and must reach neither. Which string a failure carries it in is not
// derivable from the error's type: a transport failure surfaces as a
// *url.Error rendering the whole request URL, while a push service answering
// non-2xx comes back as a *webpush.StatusError whose body is the RFC 7807
// problem+json RFC 8030 §8.2 asks for — and problem+json's `instance` member
// names that same URL. Keying on *url.Error therefore redacts one shape and
// waves the other through. The redaction is driven instead by the endpoint
// the send was ADDRESSED to, which the dispatcher knows whatever the failure
// looks like; the *url.Error's own URL is redacted on top, for the cases
// where the two differ. Substituting the origin keeps the host, which is
// what makes an outage diagnosable, and drops the half that would let a log
// reader push to the phone.
func sendFailureReason(endpoint string, err error) string {
	msg := redactEndpointIn(err.Error(), endpoint)
	var ue *url.Error
	if errors.As(err, &ue) && ue.URL != "" {
		msg = redactEndpointIn(msg, ue.URL)
	}
	if len(msg) > deliveryDetailLimit {
		msg = msg[:deliveryDetailLimit]
	}
	return msg
}

// redactEndpointIn substitutes the origin for EVERY occurrence of endpoint
// in msg, in both spellings it can appear in.
//
// Every occurrence, because a single failure names it more than once —
// problem+json repeats the resource in `instance` and again in the
// human-readable detail. Both spellings, because net/url.Error and fmt
// render a URL with %q, which escapes what strconv.Quote escapes: an
// endpoint carrying such a byte (a registry restored from backup or edited
// by hand holds whatever it holds — Subscription.Validate only gates the
// door) appears escaped in the message and the raw substitution misses it.
func redactEndpointIn(msg, endpoint string) string {
	if endpoint == "" {
		return msg
	}
	redacted := redactedEndpoint(endpoint)
	msg = strings.ReplaceAll(msg, endpoint, redacted)
	if quoted := strconv.Quote(endpoint); quoted != `"`+endpoint+`"` {
		msg = strings.ReplaceAll(msg, quoted[1:len(quoted)-1], redacted)
	}
	return msg
}

// redactedEndpoint reduces a push endpoint to its origin. An endpoint that
// will not parse is replaced wholesale rather than partially — an
// unparseable URL is the case where we know least about which part is the
// secret.
func redactedEndpoint(endpoint string) string {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" {
		return "[endpoint]"
	}
	return u.Scheme + "://" + u.Host
}
