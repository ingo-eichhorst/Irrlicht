// Command irrlichtrelay is the standalone relay server: daemons push their
// session events to it over a WebSocket, and it fans them out to connected
// macOS/web clients while re-serving the dashboard and the daemon's HTTP API
// (/api/v1/sessions, /api/v1/agents, /api/v1/version) from an in-memory cache.
//
// v0 is deliberately thin: single node, in-memory only, no auth, no TLS, no
// persistence. State is rebuilt from each daemon's reconnect daemon_snapshot.
// See docs/relay-protocol.md.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"mime"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"irrlicht/core/cmd/irrlichtrelay/push"
	"irrlicht/core/domain/notify"
	"irrlicht/core/pkg/onetimecode"
	"irrlicht/core/pkg/webpush"
)

// Version is injected at build time via -ldflags "-X main.Version=x.y.z".
var Version = "dev"

const (
	envUIDir         = "IRRLICHT_UI_DIR"
	envMaxMsgBytes   = "IRRLICHT_RELAY_MAX_MSG_BYTES"
	envMaxConns      = "IRRLICHT_RELAY_MAX_CONNS"
	envMaxConnsPerIP = "IRRLICHT_RELAY_MAX_CONNS_PER_IP"
	envVAPIDSubject  = "IRRLICHT_RELAY_VAPID_SUBJECT"
)

// defaultVAPIDSubject is the RFC 8292 §2.1 `sub` claim used when the
// operator names none. The claim is mandatory in practice — Apple Web Push
// and Mozilla autopush reject a JWT without it — so the choice is between a
// default and refusing to serve push at all, and a relay that will not start
// because nobody typed a contact address is a worse failure than one that
// identifies the software instead of its operator. It is a real https: URI
// that describes what is pushing, which is what a push service reaching for
// `sub` is looking for; an operator who wants to be reachable personally
// sets --vapid-subject to their own mailto:.
const defaultVAPIDSubject = "https://github.com/ingo-eichhorst/Irrlicht"

// envInt64 returns the int64 value of env var name, or def when unset/unparseable.
func envInt64(name string, def int64) int64 {
	if v, err := strconv.ParseInt(os.Getenv(name), 10, 64); err == nil {
		return v
	}
	return def
}

// envInt returns the int value of env var name, or def when unset/unparseable.
func envInt(name string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return v
	}
	return def
}

// tokenReloadInterval is how often a serving relay re-checks the tokens file's
// mtime so `token revoke` (a separate process) propagates without a restart.
const tokenReloadInterval = 2 * time.Second

// tokensFileFlag is the --auth flag value (bare or "tokens-file:PATH"-prefixed)
// that selects the hashed bearer-token store, and the sentinel compared
// against a stripped prefix to detect the bare (no-path) form.
const tokensFileFlag = "tokens-file"

// dataDirFlagName names the state directory on serve, token and enroll alike.
const dataDirFlagName = "data-dir"

// allowUnauthenticatedFlag is the name of the flag that lets a relay without
// tokens listen beyond loopback.
const allowUnauthenticatedFlag = "allow-unauthenticated"

func main() {
	args := os.Args[1:]
	if len(args) > 0 && (args[0] == "--version" || args[0] == "-v") {
		fmt.Printf("irrlichtrelay version %s\n", Version)
		fmt.Printf("Built with %s %s/%s\n", runtime.Version(), runtime.GOOS, runtime.GOARCH)
		return
	}
	// Subcommand dispatch: `serve` (the default when the first arg is a flag or
	// absent) runs the relay; `token issue|list|revoke` manages the bearer-token
	// store. Anything else is an error.
	cmd := "serve"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	switch cmd {
	case "serve":
		runServe(args)
	case "token":
		runToken(args)
	case "enroll":
		runEnroll(args)
	default:
		fmt.Fprintf(os.Stderr, "irrlichtrelay: unknown command %q (want serve|token|enroll)\n", cmd)
		os.Exit(2)
	}
}

// dataDir is the relay's per-user state directory, mirroring irrlichd's: the
// IRRLICHT_HOME override, else ~/.local/share/irrlicht. It holds the hashed
// tokens file when --auth tokens-file is given without an explicit path.
func dataDir() string {
	if v := os.Getenv("IRRLICHT_HOME"); v != "" {
		return v
	}
	home, _ := os.UserHomeDir()
	if home == "" {
		return "/tmp/irrlicht"
	}
	return filepath.Join(home, ".local", "share", "irrlicht")
}

// serveConfig holds the parsed `serve` flags.
type serveConfig struct {
	addr                 string
	tlsCert              string
	tlsKey               string
	auth                 string
	allowUnauthenticated bool
	publicURL            string
	originAllowlist      string
	dataDirFlag          string
	vapidSubject         string
	lim                  limits
}

// parseServeFlags parses the `serve` flag set, seeding the connection-cap
// defaults from env when set (env < flag), mirroring IRRLICHT_UI_DIR.
func parseServeFlags(args []string) serveConfig {
	fs := flag.NewFlagSet("irrlichtrelay serve", flag.ExitOnError)
	// Loopback by default: a no-auth relay must not be reachable from the LAN
	// unless explicitly asked. Pass --addr 0.0.0.0:7839 to expose it, together
	// with --auth: refuseExposureWithoutAuth stops the start otherwise.
	addr := fs.String("addr", "127.0.0.1:7839", "TCP address to listen on; defaults to loopback (use 0.0.0.0:7839 to expose on the LAN)")
	tlsCert := fs.String("tls-cert", "", "PEM certificate file for native TLS (wss://); pair with --tls-key")
	tlsKey := fs.String("tls-key", "", "PEM private-key file for native TLS (wss://); pair with --tls-cert")
	auth := fs.String("auth", "off", "authentication: 'off' (trusted LAN, accept any hello) or 'tokens-file[:PATH]' (verify a hashed bearer token; PATH defaults to <data-dir>/tokens.json)")
	allowUnauthenticated := fs.Bool(allowUnauthenticatedFlag, false, "start on an address beyond loopback with --auth off: anyone who can reach it reads every session and can send sessions as a daemon")
	publicURL := fs.String("public-url", "", "phone-reachable HTTPS origin used for Elfdans QR pairing (for example https://relay.example.com)")
	originAllowlist := fs.String("origin-allowlist", "", "comma-separated hosts the relay is reached under: allowed as Origin of browser WS clients (empty = loopback origins only) and, with --auth off, as Host of any request")
	dataDirFlag := fs.String(dataDirFlagName, "", "state directory for the tokens file (default: $IRRLICHT_HOME or ~/.local/share/irrlicht)")
	vapidSubject := fs.String("vapid-subject", os.Getenv(envVAPIDSubject), "contact `uri` signed into every push JWT as the VAPID sub claim: mailto: or https: (RFC 8292 §2.1); empty uses "+defaultVAPIDSubject)
	def := defaultLimits()
	maxMsgBytes := fs.Int64("max-msg-bytes", envInt64(envMaxMsgBytes, def.maxMsgBytes), "max inbound WebSocket message size in bytes (0 disables)")
	maxConns := fs.Int("max-conns", envInt(envMaxConns, def.maxConns), "max total concurrent connections (0 disables)")
	// Keyed on the direct peer address (X-Forwarded-For is not trusted in v1), so
	// behind a reverse proxy or shared NAT every client collapses to one IP and
	// this becomes a de-facto global cap — set 0 to disable it in that topology.
	maxConnsPerIP := fs.Int("max-conns-per-ip", envInt(envMaxConnsPerIP, def.maxConnsPerIP), "max concurrent connections per remote IP (0 disables; meaningless behind a proxy/NAT — see --max-conns)")
	_ = fs.Parse(args)
	return serveConfig{
		addr:                 *addr,
		tlsCert:              *tlsCert,
		tlsKey:               *tlsKey,
		auth:                 *auth,
		allowUnauthenticated: *allowUnauthenticated,
		publicURL:            *publicURL,
		originAllowlist:      *originAllowlist,
		dataDirFlag:          *dataDirFlag,
		vapidSubject:         *vapidSubject,
		lim:                  limits{maxMsgBytes: *maxMsgBytes, maxConns: *maxConns, maxConnsPerIP: *maxConnsPerIP},
	}
}

// mustValidTLSPair fatals unless --tls-cert and --tls-key are both set or
// both empty.
func mustValidTLSPair(cert, key string) {
	if (cert == "") != (key == "") {
		log.Fatal("--tls-cert and --tls-key must be given together")
	}
}

// resolveDataDir returns flagVal, falling back to dataDir() when unset.
func resolveDataDir(flagVal string) string {
	if flagVal != "" {
		return flagVal
	}
	return dataDir()
}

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

// refuseExposureWithoutAuth returns an error when addr is reachable from
// another machine and the relay has no bearer tokens. TLS encrypts the wire but
// does NOT authenticate the peer, so such a bind is wide open regardless of TLS
// — anyone who can reach it reads every session and can inject as a daemon.
// (A reverse proxy that terminates TLS still binds the relay on loopback, so
// this only fires on a real exposure.)
//
// It used to be a warning in the log, which nobody reads on a relay that works.
// allowed is --allow-unauthenticated, for an address that only trusted machines
// reach, such as a container port published on loopback: the warning stays then.
func refuseExposureWithoutAuth(addr string, store *authStore, allowed bool) error {
	if store != nil || isLoopback(addr) {
		return nil
	}
	if !allowed {
		return fmt.Errorf("refusing to listen on %s without tokens: anyone who can reach this address could read every session and send sessions as a daemon. "+
			"Start with --auth tokens-file (TLS alone does not authenticate), or listen on 127.0.0.1. "+
			"If only trusted machines can reach this address, add --%s", addr, allowUnauthenticatedFlag)
	}
	log.Printf("WARNING: binding %s with no --auth — anyone who can reach this address can read every session and inject as a daemon. Enable --auth (TLS alone does not authenticate), or restrict access at the network layer.", addr)
	return nil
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

// resolveVAPIDSubject validates the operator's --vapid-subject (or
// IRRLICHT_RELAY_VAPID_SUBJECT), falling back to defaultVAPIDSubject when
// it is empty. An unset subject is therefore never a failure; a SET one that
// is neither a mailto: nor an https: URI is, because RFC 8292 §2.1 admits
// only those two and a push service rejecting the JWT reports it as a 4xx
// per push, on the device, where nobody is looking. runServe checks it
// before it knows whether push is even enabled, so a bad value is refused
// under --auth off too: a flag that is quietly ignored is how an operator
// finds out at the wrong moment.
func resolveVAPIDSubject(v string) (string, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return defaultVAPIDSubject, nil
	}
	if !strings.HasPrefix(v, "mailto:") && !strings.HasPrefix(v, "https://") {
		return "", fmt.Errorf("--vapid-subject %q must be a mailto: or https: URI (RFC 8292 §2.1)", v)
	}
	return v, nil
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

// resolveTokensPath returns the --tokens-file value, falling back to
// <data-dir>/tokens.json when unset.
func resolveTokensPath(tokensFile, dataDirFlag string) string {
	if tokensFile != "" {
		return tokensFile
	}
	return filepath.Join(resolveDataDir(dataDirFlag), tokensFilename)
}

// runTokenIssue implements `token issue`.
func runTokenIssue(path, label, workspace string) {
	id, plaintext, err := issueToken(path, label, workspace)
	if err != nil {
		log.Fatalf("token issue: %v", err)
	}
	fmt.Printf("token %s issued (label %q, workspace %q)\n", id, label, workspace)
	fmt.Printf("  %s\n", plaintext)
	fmt.Println("Store it now — it is shown only once and only its hash is kept.")
}

// runTokenList implements `token list`.
func runTokenList(path string) {
	recs, err := sortedRecords(path)
	if err != nil {
		log.Fatalf("token list: %v", err)
	}
	if len(recs) == 0 {
		fmt.Println("no tokens issued")
		return
	}
	for _, r := range recs {
		ws := r.Workspace
		if ws == "" {
			ws = "-"
		}
		fmt.Printf("%s\t%s\t%s\t%s\n", r.ID, time.Unix(r.Created, 0).Format(time.RFC3339), ws, r.Label)
	}
}

// runTokenRevoke implements `token revoke`.
func runTokenRevoke(fs *flag.FlagSet, path string) {
	if len(fs.Args()) == 0 {
		log.Fatal("token revoke: want a token id")
	}
	id := fs.Args()[0]
	ok, err := revokeToken(path, id)
	if err != nil {
		log.Fatalf("token revoke: %v", err)
	}
	if !ok {
		log.Fatalf("token revoke: no token with id %q", id)
	}
	fmt.Printf("token %s revoked; the peer's next frame will be closed with %d\n", id, 4401)
}

// runToken implements `token issue|list|revoke`, operating directly on the
// hashed tokens file (no running relay required).
func runToken(args []string) {
	if len(args) == 0 {
		log.Fatal("token: want a subcommand (issue|list|revoke)")
	}
	sub, rest := args[0], args[1:]
	fs := flag.NewFlagSet("irrlichtrelay token "+sub, flag.ExitOnError)
	tokensFile := fs.String(tokensFileFlag, "", "path to the tokens file (default: <data-dir>/tokens.json)")
	dataDirFlag := fs.String(dataDirFlagName, "", "state directory for the tokens file (default: $IRRLICHT_HOME or ~/.local/share/irrlicht)")
	label := fs.String("label", "", "human label for the issued token (issue only)")
	workspace := fs.String("workspace", "", "tenant workspace the issued token is scoped to (issue only; empty = default single-tenant workspace)")
	_ = fs.Parse(rest)

	path := resolveTokensPath(*tokensFile, *dataDirFlag)

	switch sub {
	case "issue":
		runTokenIssue(path, *label, *workspace)
	case "list":
		runTokenList(path)
	case "revoke":
		runTokenRevoke(fs, path)
	default:
		log.Fatalf("token: unknown subcommand %q (want issue|list|revoke)", sub)
	}
}

// runEnroll implements `enroll new`, operating directly on the file-backed
// enrollment code store — no running relay required, mirroring how
// runToken's `token issue` operates directly on the tokens file.
func runEnroll(args []string) {
	if len(args) == 0 {
		log.Fatal("enroll: want a subcommand (new)")
	}
	sub, rest := args[0], args[1:]
	fs := flag.NewFlagSet("irrlichtrelay enroll "+sub, flag.ExitOnError)
	dataDirFlag := fs.String(dataDirFlagName, "", "state directory for the enrollment code store (default: $IRRLICHT_HOME or ~/.local/share/irrlicht)")
	label := fs.String("label", "", "human label for the desktop being enrolled (new only)")
	workspace := fs.String("workspace", "", "tenant workspace the enrolled desktop's token is scoped to (new only; empty = default single-tenant workspace)")
	publicURL := fs.String("public-url", "", "phone-reachable HTTPS origin the printed enrollment URL is built from (for example https://relay.example.com); matches the serving relay's --public-url")
	_ = fs.Parse(rest)

	ddir := resolveDataDir(*dataDirFlag)

	switch sub {
	case "new":
		runEnrollNew(ddir, *label, *workspace, *publicURL)
	default:
		log.Fatalf("enroll: unknown subcommand %q (want new)", sub)
	}
}

// runEnrollNew mints an enrollment code with no relay running and prints
// the URL a desktop pastes into its enrollment field. With no --public-url
// it prints the bare code plus enrollment's own reason (not pairing's QR
// text — there is no QR anywhere on this path) — it does not fail: the
// code is minted and usable by hand either way.
func runEnrollNew(dataDir, label, workspace, publicURL string) {
	mgr := newEnrollManager(dataDir, nil)
	code, ttl, err := mgr.Mint(workspace, label)
	if err != nil {
		log.Fatalf("enroll new: %v", err)
	}
	handoff := resolvePairingHandoff(publicURL)
	if url := handoff.enrollURL(code); url != "" {
		fmt.Println(url)
	} else {
		fmt.Println(code)
		fmt.Println(enrollUnavailableReason(handoff))
	}
	fmt.Printf("Expires in %s. Paste it into the desktop app's enrollment field — it works once.\n", ttl)
}

// requireToken wraps an HTTP API handler with the bearer-token gate. With auth
// off (store == nil) it is a pass-through, so existing no-auth deployments are
// unchanged. With auth on, the request must carry a valid token in either an
// `Authorization: Bearer <t>` header or a `?token=<t>` query param (the WS
// endpoint authenticates via the hello frame instead and is not wrapped). The
// token's identity (id + workspace) is attached to the request context so the
// handler reads only that tenant's sessions, and the push handlers key the
// subscription registry by the authenticated token.
func requireToken(store *authStore, next http.HandlerFunc) http.HandlerFunc {
	if store == nil {
		return next
	}
	return func(w http.ResponseWriter, r *http.Request) {
		token := bearerToken(r)
		id, workspace, ok := store.validate(token)
		if !ok {
			// The route pattern, not the URL: the query can carry ?token=.
			store.refusals.refused(remoteIP(r), r.Pattern, token != "", time.Now())
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next(w, r.WithContext(withIdentity(r.Context(), tokenIdentity{id: id, workspace: workspace})))
	}
}

// bearerToken extracts a token from an Authorization: Bearer header, falling
// back to the `token` query param (browsers can't set headers on some requests
// and the dashboard hydrates same-origin).
func bearerToken(r *http.Request) string {
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		return strings.TrimSpace(strings.TrimPrefix(h, "Bearer "))
	}
	return r.URL.Query().Get("token")
}

// splitCSV trims and drops empties from a comma-separated flag value.
func splitCSV(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// isLoopback reports whether a listen address binds only the loopback
// interface, so the exposure check fires only on a LAN/public bind.
func isLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	if host == "" {
		return false // empty host means all interfaces
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// resolveUIDir locates the dashboard's index.html, mirroring irrlichd's search
// order so the relay serves the same three-file dashboard in dev and packaged
// installs: env override → app bundle Resources → daemon curl-install dir →
// walk up from the executable to the repo root for platforms/web/.
func resolveUIDir() string {
	exe, _ := os.Executable()
	home, _ := os.UserHomeDir()
	return resolveUIDirFor(os.Getenv(envUIDir), exe, home)
}

// hasIndexHTML reports whether dir contains an index.html.
func hasIndexHTML(dir string) bool {
	if dir == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(dir, "index.html")) // #nosec G703 -- dir comes from the UI-dir env override, the executable's location or $HOME (resolveUIDir), never request input
	return err == nil
}

// repoWebDir returns repoRoot's platforms/web when it has an index.html, else
// "" — the repo root was found, but there's no UI inside it, so callers must
// not keep walking further up past it.
func repoWebDir(repoRoot string) string {
	if cand := filepath.Join(repoRoot, "platforms", "web"); hasIndexHTML(cand) {
		return cand
	}
	return ""
}

// walkUpForRepoWeb walks up from exe's directory (up to 8 levels) looking for
// the repo root (a directory containing .git), and returns its platforms/web
// if it has an index.html. Returns "" when exe is empty, no repo root is
// found within the walk, or the repo root has no UI.
func walkUpForRepoWeb(exe string) string {
	if exe == "" {
		return ""
	}
	dir := filepath.Dir(exe)
	for range 8 {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return repoWebDir(dir)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
	return ""
}

func resolveUIDirFor(env, exe, home string) string {
	if hasIndexHTML(env) {
		return env
	}
	if exe != "" {
		if cand := filepath.Join(filepath.Dir(exe), "..", "Resources", "web"); hasIndexHTML(cand) {
			return cand
		}
	}
	if home != "" {
		if cand := filepath.Join(home, ".local", "share", "irrlicht", "web"); hasIndexHTML(cand) {
			return cand
		}
	}
	if cand := walkUpForRepoWeb(exe); cand != "" {
		return cand
	}
	return ""
}
