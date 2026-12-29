package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"

	"irrlicht/core/cmd/irrlichtrelay/push"
	"irrlicht/core/domain/notify"
	"irrlicht/core/pkg/webpush"
)

// dispatchConcurrency bounds concurrent push POSTs. The semaphore is
// acquired inside each send goroutine, never by the observer loop, so eight
// slow push-service responses queue sends without stalling observation.
const dispatchConcurrency = 8

// deliveryDetailLimit caps the failure reason recorded in delivery health —
// it is destined for a status line, not for parsing.
const deliveryDetailLimit = 200

// pushSender is the dispatcher's delivery seam. Production is
// *webpush.Sender (its nil Client falls back to a shared 10 s-timeout
// default); tests substitute a recorder so dispatch decisions are graded
// without decrypting.
type pushSender interface {
	Send(ctx context.Context, sub webpush.Subscription, payload []byte, opts webpush.Options) error
}

// pushPayload is the encrypted-side wire shape: the notify payload plus the
// Renotify flag, which the service worker needs to decide between a buzzing
// banner and a silent replacement. It rides inside the encrypted payload —
// there is no unencrypted channel to the device to carry it.
type pushPayload struct {
	notify.Payload
	Renotify bool `json:"renotify"`
}

// --- dispatcher ---

// dispatch fans each decided push out to every subscription whose device
// token resolves to the deciding workspace. The workspace is resolved LIVE
// from the token store per send — the registry persists no workspace copy,
// so a revoked token has no workspace at all and simply matches nothing
// (docs/mobile-notifications-arc42.md §8.1).
//
// Two pushes sharing a Topic are NOT ordered against each other, and the
// window is stated here rather than closed. Each goes to its own goroutine,
// they queue on the semaphore independently, and RFC 8030 §5.4 collapse
// happens in ARRIVAL order at the push service — so the older banner wins
// whenever its POST is accepted last, and it then sits on the phone until
// that Topic's next push. The window is one scheduling delay plus one round
// trip, bounded by the sender's 10 s client timeout.
//
// What it takes to reach: two pushes on one Topic, less than a round trip
// apart. §8.4's per-(session, edge) cooldown and the 7 s ready hold-down
// keep two SESSION pushes that far apart under any healthy round trip, so
// the exposed pair is the daemon Topic — a down fired by tick and an up
// folded by handle have no minimum separation at all, and a link that flaps
// inside a slow POST can leave "disconnected" showing for a daemon that is
// back.
//
// It is left open on purpose: closing it means serializing the send
// goroutines per Topic, and a keyed lock held across a POST while the
// semaphore is saturated trades a display-ordering bug for a deadlock
// shape. The honest bound is the paragraph above, not a partial fix.
func (o *pushObserver) dispatch(workspace string, pushes []notify.Push) {
	for _, p := range pushes {
		payload, err := json.Marshal(pushPayload{Payload: p.Payload, Renotify: p.Renotify})
		if err != nil {
			log.Printf("push: marshaling %s payload: %v", p.Payload.Kind, err)
			continue
		}
		opts := webpush.Options{TTL: p.TTL, Topic: p.Topic, Urgency: webpushUrgency(p.Urgency)}
		for _, entry := range o.svc.Subscriptions() {
			ident, ok := o.auth.identityOf(entry.TokenID)
			if !ok || ident.workspace != workspace {
				continue
			}
			o.sendAsync(entry, payload, opts)
		}
	}
}

// sendAsync performs one delivery in its own goroutine, bounded by the
// dispatch semaphore, and records the outcome — success or failure, with a
// short reason — as the token's delivery health (§8.3: every attempt leaves
// a visible verdict). A gone subscription (404/410) is pruned rather than
// retried: the phone re-subscribes with its stored device token on its next
// open.
//
// Both waits select on the observer's context: a goroutine queued behind
// the semaphore when the relay stops never opens its request at all, and
// one already POSTing has that request cancelled. Neither is a delivery
// verdict, so neither writes delivery health — overwriting a real outcome
// with "context canceled" at every shutdown would make the §8.3 panel
// answer "the last attempt failed" for a subscription that is fine.
func (o *pushObserver) sendAsync(entry push.Entry, payload []byte, opts webpush.Options) {
	o.inflight.Add(1)
	go func() {
		defer o.inflight.Done()
		select {
		case o.sem <- struct{}{}:
		case <-o.ctx.Done():
			return
		}
		defer func() { <-o.sem }()
		err := o.sender.Send(o.ctx, entry.Subscription, payload, opts)
		if err != nil && o.ctx.Err() != nil {
			return
		}
		o.recordSendOutcome(entry, err)
	}()
}

// sendVerdict is what one delivery attempt amounted to: when it happened,
// whether it landed, whether the push service declared the subscription gone
// (in which case it has just been pruned), and the redacted reason if it
// failed. The dispatcher discards it — delivery health is its only
// consumer — while the synchronous test notification answers with it.
type sendVerdict struct {
	at     int64
	ok     bool
	gone   bool
	reason string
}

// recordSendOutcome turns one Send result into the §8.3 delivery-health
// record, pruning a subscription the push service reports gone (404/410)
// rather than retrying it — the phone re-subscribes with its stored device
// token on its next open.
//
// The dispatcher's async sends and the synchronous test notification share
// it, so what an outcome MEANS cannot differ between the path a user's
// notifications take and the path the diagnostic reports on. A diagnostic
// with its own idea of "delivered" is a diagnostic that can disagree with
// the thing it exists to describe.
func (o *pushObserver) recordSendOutcome(entry push.Entry, err error) sendVerdict {
	v := sendVerdict{at: o.now().Unix(), ok: err == nil}
	if err == nil {
		o.svc.SetDeliveryStatus(entry.TokenID, push.DeliveryStatus{At: v.at, OK: true})
		return v
	}
	v.reason = sendFailureReason(entry.Subscription.Endpoint, err)
	if errors.Is(err, webpush.ErrSubscriptionGone) {
		v.gone = true
		// The webpush error already names only the endpoint's origin,
		// never the path (the subscription's capability secret).
		log.Printf("push: subscription for token %s is gone — pruning: %s", entry.TokenID, v.reason)
		if derr := o.svc.DeleteSubscription(entry.TokenID); derr != nil {
			log.Printf("push: pruning subscription for token %s: %v", entry.TokenID, derr)
		}
	} else {
		log.Printf("push: delivery to token %s failed: %s", entry.TokenID, v.reason)
	}
	o.svc.SetDeliveryStatus(entry.TokenID, push.DeliveryStatus{At: v.at, OK: false, Detail: v.reason})
	return v
}

// webpushUrgency maps the policy's urgency onto the RFC 8030 header value.
func webpushUrgency(u notify.Urgency) webpush.Urgency {
	if u == notify.UrgencyHigh {
		return webpush.UrgencyHigh
	}
	return webpush.UrgencyNormal
}
