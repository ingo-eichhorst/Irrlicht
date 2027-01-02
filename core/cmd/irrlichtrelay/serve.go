package main

import (
	"context"
	"log"
	"mime"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"irrlicht/core/cmd/irrlichtrelay/push"
	"irrlicht/core/domain/notify"
	"irrlicht/core/pkg/onetimecode"
	"irrlicht/core/pkg/webpush"
)

// tokenReloadInterval is how often a serving relay re-checks the tokens file's
// mtime so `token revoke` (a separate process) propagates without a restart.
const tokenReloadInterval = 2 * time.Second

// buildAuthStore builds the bearer-token store from the --auth flag value, or
// nil when auth is off. Fatals on an invalid --auth value or an unreadable
// tokens file.
func buildAuthStore(auth, ddir string) *authStore {
	switch {
	case auth == "off":
		return nil
	case auth == tokensFileFlag || strings.HasPrefix(auth, "tokens-file:"):
		// TrimPrefix leaves a bare "tokens-file" (no colon) untouched and turns
		// "tokens-file:PATH" into PATH; both the bare form and an empty PATH mean
		// "use the default path".
		path := strings.TrimPrefix(auth, "tokens-file:")
		if path == "" || path == tokensFileFlag {
			path = filepath.Join(ddir, tokensFilename)
		}
		s, err := newAuthStore(path)
		if err != nil {
			log.Fatalf("loading tokens file %s: %v", path, err)
		}
		log.Printf("auth enabled: %d token(s) loaded from %s", len(s.hashes), path)
		return s
	default:
		log.Fatalf("invalid --auth %q (want off | tokens-file[:PATH])", auth)
		return nil
	}
}

// relayServices groups the optional services used by the relay's HTTP surface.
type relayServices struct {
	store    *authStore
	push     *push.Service
	notifier testNotifier
	pairing  pairingHandoff
	enroll   *onetimecode.Manager
}

// buildEnrollManager constructs the relay's enrollment code manager for an
// auth-enabled relay, or nil with --auth off — enrollment mints an ordinary
// bearer token, so like buildPushService it presupposes a token store, but
// independently of push: it is built and gated on store alone, not on
// whether pushSvc is non-nil (docs/mobile-notifications-arc42.md §8.1).
func buildEnrollManager(store *authStore, ddir string) *onetimecode.Manager {
	if store == nil {
		return nil
	}
	return newEnrollManager(ddir, nil)
}

// buildMux wires the relay's WS, JSON, push, pairing, and dashboard routes.
func buildMux(h *hub, services relayServices) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/sessions/stream", h.ServeWS)
	// The data endpoints carry the same session content as the WS stream, so
	// they get the same bearer-token gate when --auth is on; otherwise the WS
	// would be authenticated while a plain `curl /api/v1/sessions` leaked
	// everything. version stays open as an unauthenticated health check.
	mux.HandleFunc("GET /api/v1/sessions", requireToken(services.store, handleSessions(h)))
	mux.HandleFunc("GET /api/v1/agents", requireToken(services.store, handleAgents(h)))
	historyRoute := crossOrigin(h, requireToken(services.store, handleHistory(h)))
	mux.HandleFunc("GET /api/v1/history", historyRoute)
	mux.HandleFunc("OPTIONS /api/v1/history", historyRoute)
	mux.HandleFunc("GET /api/v1/version", handleVersion(Version))
	registerPushRoutes(mux, services)
	registerPairingHandoffRoutes(mux, services.pairing)
	registerEnrollRoutes(mux, services.enroll, services.store, services.pairing)
	registerEnrollHandoffRoute(mux, services.pairing)

	if uiDir := resolveUIDir(); uiDir != "" {
		log.Printf("serving dashboard from %s", uiDir)
		mux.Handle("/", http.FileServer(http.Dir(uiDir)))
	} else {
		log.Printf("dashboard UI not found — set %s to the directory containing index.html", envUIDir)
		mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "dashboard UI not found", http.StatusServiceUnavailable)
		})
	}
	return mux
}

// listenAndServe runs srv with or without native TLS depending on tlsEnabled.
func listenAndServe(srv *http.Server, tlsEnabled bool, tlsCert, tlsKey string) error {
	if tlsEnabled {
		return srv.ListenAndServeTLS(tlsCert, tlsKey)
	}
	return srv.ListenAndServe()
}

// listenParams bundles startListening's addressing and TLS parameters.
type listenParams struct {
	addr       string
	tlsCert    string
	tlsKey     string
	tlsEnabled bool
}

// startListening runs srv in a goroutine, logging the scheme/address and
// fataling on any listen error other than a graceful Shutdown.
func startListening(srv *http.Server, p listenParams) {
	go func() {
		scheme := "ws"
		if p.tlsEnabled {
			scheme = "wss"
		}
		log.Printf("irrlichtrelay %s listening on %s (%s://)", Version, p.addr, scheme)
		if err := listenAndServe(srv, p.tlsEnabled, p.tlsCert, p.tlsKey); err != nil && err != http.ErrServerClosed {
			log.Fatalf("listen on %s failed: %v", p.addr, err)
		}
	}()
}

// newRelayPushSender builds the dispatcher's production delivery seam: the
// relay's own VAPID identity, which signs every POST (RFC 8292), together
// with the `sub` contact claim that RFC requires and Apple Web Push and
// Mozilla autopush enforce. An empty subject falls back here as well as in
// resolveVAPIDSubject: webpush.Sender omits the claim entirely for one, so
// a second construction site that forgot to resolve would ship exactly the
// JWT iOS refuses, and there is no value of subject worth that.
func newRelayPushSender(svc *push.Service, subject string) *webpush.Sender {
	if subject == "" {
		subject = defaultVAPIDSubject
	}
	return &webpush.Sender{Key: svc.VAPIDKey(), Subject: subject}
}

// runServe parses the serve flags and runs the relay until SIGINT/SIGTERM.
func runServe(args []string) {
	cfg := parseServeFlags(args)
	mustValidTLSPair(cfg.tlsCert, cfg.tlsKey)
	tlsEnabled := cfg.tlsCert != ""

	vapidSubject, err := resolveVAPIDSubject(cfg.vapidSubject)
	if err != nil {
		log.Fatal(err)
	}

	ddir := resolveDataDir(cfg.dataDirFlag)
	store := buildAuthStore(cfg.auth, ddir)
	if err := refuseExposureWithoutAuth(cfg.addr, store, cfg.allowUnauthenticated); err != nil {
		log.Fatal(err)
	}
	pushSvc := buildPushService(store, ddir)
	enrollMgr := buildEnrollManager(store, ddir)
	pairing := resolvePairingHandoff(cfg.publicURL)
	if cfg.publicURL != "" && pairing.publicURL == "" {
		log.Printf("WARNING: %s", pairing.unavailableReason)
	}

	// Serve web assets with correct Content-Type regardless of the host OS
	// mime database (matches irrlichd).
	_ = mime.AddExtensionType(".js", "application/javascript")
	_ = mime.AddExtensionType(".css", "text/css")

	allowedOrigins := splitCSV(cfg.originAllowlist)
	if len(allowedOrigins) == 0 {
		log.Print("browser origins: loopback only — to open the dashboard under another host name, start with --origin-allowlist <host>")
	}
	h := newHubWithAuth(store, allowedOrigins, cfg.lim)

	// One observer, built before the mux and handed to both: it is the hub's
	// push hook AND the test endpoint's send path, so the diagnostic and the
	// notifications it diagnoses share a sender by construction rather than
	// by two call sites agreeing (docs/mobile-notifications-arc42.md §8.3).
	// Nil exactly when push is off, which is what registerPushRoutes checks.
	var obs *pushObserver
	if pushSvc != nil {
		obs = newPushObserver(pushSvc, store, newRelayPushSender(pushSvc, vapidSubject), notify.Config{}, nil)
	}
	mux := buildMux(h, relayServices{store: store, push: pushSvc, notifier: obs, pairing: pairing, enroll: enrollMgr})

	stop := make(chan struct{})
	if store != nil {
		go store.watch(stop, tokenReloadInterval)
		// The subscription orphan prune rides the same cadence as the token
		// watch: a revoked device token loses its delivery address within
		// the same tick its WS access dies
		// (docs/mobile-notifications-arc42.md §8.1).
		go pushSvc.PruneLoop(stop, tokenReloadInterval, store.valid)
	}
	if obs != nil {
		// The transition observer bridges the hub's event flow to phones
		// (docs/mobile-notifications-arc42.md §5.1). Hooked before serving
		// and stopped with the serve lifecycle; with push disabled the hook
		// stays nil and the hub's behavior is unchanged.
		h.setPushHook(obs)
		go obs.run(stop)
	}

	// WS connections are hijacked by gorilla after the upgrade, so the only
	// server-level timeout that applies is the header read.
	srv := &http.Server{
		Addr:              cfg.addr,
		Handler:           knownHostsOnly(h, cfg, pairing.publicURL, mux),
		ReadHeaderTimeout: 10 * time.Second,
	}
	startListening(srv, listenParams{addr: cfg.addr, tlsCert: cfg.tlsCert, tlsKey: cfg.tlsKey, tlsEnabled: tlsEnabled})

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	<-sig
	log.Print("shutting down")
	close(stop)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
}
