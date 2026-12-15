package main

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"mime"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
)

// The workspace: Eriphe's own interface, served by eriphe-core on its own
// HTTPS listener. Server-rendered pages (html/template), htmx for the forms
// and actions, Server-Sent Events for what changes. The conversation with
// the brain is in the middle, its tasks on the side, the permissions it
// waits for inline in the conversation, and the settings behind.

//go:embed web/templates/*.html web/static/*
var webFS embed.FS

// The workspace's fonts (web/espace, built into static/espace) go out with
// their type: Go's own table has none for them, and a machine may have none.
func init() { mime.AddExtensionType(".woff2", "font/woff2") }

// WebConfig turns the workspace on.
type WebConfig struct {
	Listen   string `json:"listen"` // default 0.0.0.0:8443
	CertFile string `json:"cert_file,omitempty"`
	KeyFile  string `json:"key_file,omitempty"`
	// Names and addresses for the self-signed certificate, besides this
	// machine's own and public_url's.
	Hostnames   []string `json:"hostnames,omitempty"`
	Lang        string   `json:"lang,omitempty"`         // fr (default) or en
	SessionDays int      `json:"session_days,omitempty"` // how long a login lasts, 30 by default
	// How one signs in (web_signin.go); without it, Settings → Account says.
	Auth *AuthConfig `json:"auth,omitempty"`
	// The workspace's address, e.g. https://eriphe.example.org behind a
	// reverse proxy (web_address.go). auth.external_url works too; this wins.
	ExternalURL string `json:"external_url,omitempty"`
}

type web struct {
	c         *core
	cfg       WebConfig
	now       func() time.Time
	pages     map[string]pageTemplates
	limiter   *loginLimiter
	testLimit *testLimiter // the tool form's connection tests
	langSet   bool         // web.lang is given: it wins over the browser's language
	trusted   bool         // served with a certificate of the configuration: HSTS
	sessions  time.Duration
	idle      time.Duration

	fileAuth *signin // the configuration file's sign-in, if it has one
	authMu   sync.Mutex
	authRaw  string  // the workspace's sign-in settings, as stored
	authCur  *signin // and read
	sso      *ssoState

	mu   sync.Mutex
	wake chan struct{} // closed and replaced when something happens here

	patterns []string // what routes registered, for the CSRF test (web_csrf_test.go)
}

// webMux is the workspace's mux; it keeps the patterns registered, so a
// test can walk every route.
type webMux struct {
	*http.ServeMux
	patterns []string
}

func (m *webMux) Handle(pattern string, h http.Handler) {
	m.patterns = append(m.patterns, pattern)
	m.ServeMux.Handle(pattern, h)
}

func (m *webMux) HandleFunc(pattern string, h func(http.ResponseWriter, *http.Request)) {
	m.Handle(pattern, http.HandlerFunc(h))
}

// providerRoutes are the pages a connection's provider brings, registered
// from its own file (web_github.go).
var providerRoutes []func(*web, *webMux)

func newWeb(c *core, cfg WebConfig) (*web, error) {
	if cfg.Listen == "" {
		cfg.Listen = "0.0.0.0:8443"
	}
	langSet := cfg.Lang == "fr" || cfg.Lang == "en"
	if cfg.Lang != "en" {
		cfg.Lang = "fr"
	}
	if cfg.SessionDays <= 0 {
		cfg.SessionDays = 30
	}
	w := &web{c: c, cfg: cfg, now: time.Now, limiter: newLoginLimiter(), testLimit: newTestLimiter(), wake: make(chan struct{}),
		trusted: cfg.CertFile != "", sessions: time.Duration(cfg.SessionDays) * 24 * time.Hour, idle: 7 * 24 * time.Hour,
		sso: newSSOState(), langSet: langSet}
	w.cfg.ExternalURL = strings.TrimRight(strings.TrimSpace(cfg.ExternalURL), "/")
	if err := (&AuthConfig{ExternalURL: w.cfg.ExternalURL}).check(); err != nil {
		return nil, fmt.Errorf("web.external_url must be an https address without a path, e.g. https://eriphe.example.org")
	}
	if cfg.Auth != nil {
		a := *cfg.Auth
		if w.cfg.ExternalURL != "" {
			a.ExternalURL = w.cfg.ExternalURL
		}
		var err error
		if w.fileAuth, err = newSignin(a, true); err != nil {
			return nil, err
		}
	}
	pages, err := parsePages()
	if err != nil {
		return nil, err
	}
	w.pages = pages
	w.startPush()     // web_push.go
	w.startChannels() // web_channels.go
	return w, nil
}

// pageTemplates is a page's templates: as parsed, and ready to run in
// each language.
type pageTemplates struct {
	base   *template.Template            // never executed, so it can be cloned
	byLang map[string]*template.Template // a clone of base with lang's helpers
}

// parsePages reads the templates once per process (they are embedded):
// every page is the layout plus its own file, with the shared ones beside.
// Each language gets its own clone, escaped at its first run and then
// executed as it is: a template runs safely in parallel.
var parsePages = sync.OnceValues(func() (map[string]pageTemplates, error) {
	pages := map[string]pageTemplates{}
	files, err := fs.Glob(webFS, "web/templates/*.html")
	if err != nil {
		return nil, err
	}
	common := []string{"web/templates/layout.html"}
	for _, name := range sharedTemplates {
		common = append(common, "web/templates/"+name+".html")
	}
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".html")
		if name == "layout" || containsStr(sharedTemplates, name) {
			continue
		}
		base, err := template.New(name).Funcs(templateFuncs("fr")).ParseFS(webFS, append(common, f)...)
		if err != nil {
			return nil, err
		}
		p := pageTemplates{base: base, byLang: map[string]*template.Template{}}
		for _, lang := range []string{"fr", "en"} {
			t, err := base.Clone()
			if err != nil {
				return nil, err
			}
			p.byLang[lang] = t.Funcs(templateFuncs(lang))
		}
		pages[name] = p
	}
	return pages, nil
})

// in is the page's templates in lang.
func (p pageTemplates) in(lang string) (*template.Template, error) {
	if t, ok := p.byLang[lang]; ok {
		return t, nil
	}
	t, err := p.base.Clone()
	if err != nil {
		return nil, err
	}
	return t.Funcs(templateFuncs(lang)), nil
}

// sharedTemplates are the files of definitions every page has, not pages.
var sharedTemplates = []string{"parts", "catalog", "tools", "apps", "connections", "places", "agents", "remote", "folders", "push", "skills", "cards", "activity", "access", "bot", "monitors", "voice"}

// notify wakes the event streams at once, rather than at their next tick.
func (w *web) notify() {
	w.mu.Lock()
	close(w.wake)
	w.wake = make(chan struct{})
	w.mu.Unlock()
}

func (w *web) waker() <-chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.wake
}

func (w *web) routes() http.Handler {
	mux := &webMux{ServeMux: http.NewServeMux()}
	static, _ := fs.Sub(webFS, "web/static")
	files := http.FileServerFS(static)
	mux.Handle("GET /static/", http.StripPrefix("/static/", cacheFor(files, 24*time.Hour)))
	// The worker's scope is where it is served from: the root.
	mux.HandleFunc("GET /sw.js", handleServiceWorker)
	mux.HandleFunc("GET /manifest.webmanifest", w.handleManifest)
	mux.HandleFunc("GET /health", func(rw http.ResponseWriter, _ *http.Request) { rw.Write([]byte("ok\n")) })

	mux.HandleFunc("GET /setup", w.handleSetupPage)
	mux.HandleFunc("POST /setup", w.handleSetup)
	mux.HandleFunc("GET /login", w.handleLoginPage)
	mux.HandleFunc("POST /login", w.handleLogin)
	mux.Handle("POST /logout", w.auth(w.handleLogout))
	// The provider's sign-in (web_oidc.go); the callback comes from its
	// site, without the session cookie: the flow's own cookie binds it.
	mux.HandleFunc("GET /auth/login", w.handleSSOStart)
	mux.HandleFunc("GET /auth/callback", w.handleSSOCallback)
	mux.Handle("POST /lang", w.auth(w.handleLang))

	mux.Handle("GET /{$}", w.auth(w.handleHome)) // the graph workspace, after the wizard (web_pages.go)
	mux.Handle("GET /events", w.auth(w.handleEvents))
	// A message carries its files: the body may hold them all, and a little more.
	mux.Handle("POST /messages", http.MaxBytesHandler(w.auth(w.handleSend), maxAttached*maxAttachedSize+1<<20))
	mux.Handle("DELETE /messages/{seq}", w.auth(w.handleWithdraw)) // a message that waits, withdrawn (messages_waiting.go)
	mux.Handle("GET /tasks/{id}", w.auth(w.handleTask))
	mux.Handle("POST /brain/retry", w.auth(w.handleBrainRetry))
	mux.Handle("POST /tasks/{id}/answer", w.auth(w.handleAnswer))
	mux.Handle("POST /tasks/{id}/reply", w.auth(w.handleReply))
	mux.Handle("POST /tasks/{id}/stop", w.auth(w.handleStop))

	// The settings' list of entries: the first level on a phone. A wide
	// screen has the list as its sidebar and opens the first entry, the
	// agents, instead (early.js).
	mux.Handle("GET /settings", w.auth(func(rw http.ResponseWriter, r *http.Request, s *session) {
		w.render(rw, r, s, "settings", "", page{Title: "settings.title", Nav: "settings", View: "index"})
	}))
	w.deviceRoutes(mux) // web_devices.go
	mux.Handle("POST /settings/updates/night", w.auth(w.handleNightUpdates))
	mux.Handle("POST /settings/updates/request", w.auth(w.handleUpdateNow))
	mux.Handle("GET /settings/updates/core", w.auth(w.handleUpdateState))
	mux.Handle("GET /settings/updates/all", w.auth(w.handleUpdateAllButton))
	mux.Handle("POST /settings/updates/all", w.auth(w.handleUpdateAll))
	mux.Handle("POST /settings/updates/check", w.auth(w.handleCheckUpdates))
	w.accessRoutes(mux) // web_access_list.go
	w.agentRoutes(mux)  // web_agents.go
	mux.Handle("GET /settings/tools", w.auth(w.handleTools))
	mux.Handle("GET /settings/tools/new", w.auth(w.handleNewTool))
	mux.Handle("GET /settings/tools/add", w.auth(w.handleGallery)) // web_gallery.go
	mux.Handle("GET /settings/tools/add/other", w.auth(w.handleDiscover))
	mux.Handle("POST /settings/tools/add/other", w.auth(w.handleDiscover))
	mux.Handle("POST /settings/tools", w.auth(w.handleSaveTool))
	mux.Handle("GET /settings/tools/{name}/edit", w.auth(w.handleEditTool))
	mux.Handle("POST /settings/tools/{name}", w.auth(w.handleSaveTool))
	mux.Handle("POST /settings/tools/{name}/delete", w.auth(w.handleDeleteTool))
	mux.Handle("POST /settings/tools/{name}/paste", w.auth(w.handlePasteConnect)) // web_paste.go
	mux.Handle("GET /settings/tools/{name}/row", w.auth(w.handleToolRow))
	mux.Handle("GET /settings/tools/{name}/access", w.auth(w.handleToolAccess)) // web_access.go
	mux.Handle("POST /settings/tools/{name}/access", w.auth(w.handleSaveToolAccess))
	mux.Handle("POST /settings/tools/{name}/allowed/delete", w.auth(w.handleForgetAction))
	mux.Handle("POST /settings/tools/{name}/web", w.auth(w.handleToolWeb))          // tool_web.go
	mux.Handle("POST /settings/tools/{name}/approve", w.auth(w.handleApproveTools)) // tool_pins.go
	mux.Handle("POST /settings/tools/{name}/title", w.auth(w.handleToolTitle))
	mux.Handle("POST /settings/tools/{name}/use", w.auth(w.handleToolUse))
	mux.Handle("POST /settings/web", w.auth(w.handleWebValue))             // web_lent_access.go
	mux.Handle("GET /settings/credentials/new", w.auth(w.handleNewAccess)) // web_lent_access.go
	mux.Handle("GET /settings/credentials/{name}/edit", w.auth(w.handleEditAccess))
	mux.Handle("POST /settings/credentials", w.auth(w.handleSaveAccess))
	mux.Handle("POST /settings/credentials/{name}", w.auth(w.handleSaveAccess))
	mux.Handle("POST /settings/credentials/{name}/delete", w.auth(w.handleDeleteAccess))
	mux.Handle("POST /settings/credentials/{name}/test", w.auth(w.handleTestAccess))
	mux.Handle("POST /settings/tool-test", w.auth(w.handleTestTool))
	mux.Handle("POST /settings/tool-test/{name}", w.auth(w.handleTestTool))
	mux.Handle("POST /settings/secrets", w.auth(w.handleSetSecret))
	mux.Handle("POST /settings/secrets/import", w.auth(w.handleImportSecret))
	mux.Handle("POST /settings/secrets/{name}/delete", w.auth(w.handleDeleteSecret))
	mux.Handle("POST /settings/servers/{name}/connect", w.auth(w.handleServerConnect))
	mux.Handle("POST /settings/servers/{name}/callback", w.auth(w.handleServerCallback))
	// The authorization redirect comes from the vendor's site, without the
	// session cookie (SameSite=Strict): the flow's own cookie binds it.
	mux.HandleFunc("GET /oauth/callback", w.handleOAuthCallback)
	mux.Handle("GET /settings/account", w.auth(w.handleAccount))
	mux.Handle("POST /settings/password", w.auth(w.handlePassword))
	mux.Handle("POST /settings/signin", w.auth(w.handleSaveSignin))   // web_signin_settings.go
	mux.Handle("POST /settings/address", w.auth(w.handleSaveAddress)) // web_address.go
	mux.Handle("POST /settings/signin/issuer", w.auth(w.handleTestIssuer))
	mux.Handle("POST /settings/signin/try", w.auth(w.handleTrySignin))
	w.intentionRoutes(mux)      // web_intentions.go
	w.remoteRoutes(mux)         // web_remote.go
	w.appRoutes(mux)            // connection_apps.go
	w.connectionRoutes(mux)     // web_connections.go
	w.signInDeclaredRoutes(mux) // web_signin_declared.go
	w.placeRoutes(mux)          // web_places.go
	w.folderRoutes(mux)         // web_folders.go
	w.skillRoutes(mux)          // web_skills.go
	w.monitorRoutes(mux)        // web_monitors.go
	w.welcomeRoutes(mux)        // web_welcome.go
	w.pushRoutes(mux)           // web_push.go
	w.voiceRoutes(mux)          // web_voice.go
	w.channelRoutes(mux)        // web_channels.go
	w.whereRoutes(mux)          // web_where.go
	w.alertRoutes(mux)          // web_alerts.go
	w.activityRoutes(mux)       // web_activity.go
	w.cardRoutes(mux)           // web_convo_cards.go
	w.graphRoutes(mux)          // web_graph.go
	w.gestureRoutes(mux)        // web_gestures.go
	w.itemOpenRoutes(mux)       // item_open.go
	w.actRoutes(mux)            // page_acts.go
	for _, routes := range providerRoutes {
		routes(w, mux)
	}
	w.patterns = mux.patterns
	return w.headers(mux)
}

var (
	assetOnce sync.Once
	assetHash string
)

// handleManifest serves the app's manifest with the assistant's name: the
// installed app is called as the user calls it. The browser fetches it
// without the session's cookies: it is in the workspace's language.
func (w *web) handleManifest(rw http.ResponseWriter, _ *http.Request) {
	raw, err := fs.ReadFile(webFS, "web/static/manifest.webmanifest")
	var m map[string]any
	if err == nil {
		err = json.Unmarshal(raw, &m)
	}
	if err != nil {
		http.Error(rw, "no manifest", http.StatusInternalServerError)
		return
	}
	m["name"], m["short_name"] = assistantName(), assistantName()
	m["lang"], m["description"] = w.cfg.Lang, tr(w.cfg.Lang, "app.tagline")
	rw.Header().Set("Content-Type", "application/manifest+json")
	rw.Header().Set("Cache-Control", "no-cache")
	json.NewEncoder(rw).Encode(m)
}

// handleServiceWorker serves the worker with the static files' version in
// it: each update of the workspace installs a new worker, with a fresh cache.
func handleServiceWorker(rw http.ResponseWriter, _ *http.Request) {
	raw, err := fs.ReadFile(webFS, "web/static/sw.js")
	if err != nil {
		http.Error(rw, "no worker", http.StatusInternalServerError)
		return
	}
	rw.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	rw.Header().Set("Cache-Control", "no-cache")
	rw.Write(bytes.Replace(raw, []byte("__VERSION__"), []byte(assetVersion()), 1))
}

// assetVersion changes with the content of the static files, so a browser
// fetches the new stylesheet and scripts after each update instead of
// keeping the cached ones.
func assetVersion() string {
	assetOnce.Do(func() {
		h := sha256.New()
		fs.WalkDir(webFS, "web/static", func(path string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				raw, _ := webFS.ReadFile(path)
				h.Write([]byte(path))
				h.Write(raw)
			}
			return nil
		})
		assetHash = hex.EncodeToString(h.Sum(nil))[:12]
	})
	return assetHash
}

func cacheFor(h http.Handler, d time.Duration) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("Cache-Control", fmt.Sprintf("public, max-age=%d", int(d.Seconds())))
		h.ServeHTTP(rw, r)
	})
}

// headers sets the security headers of every answer: no inline script or
// style, no framing, no referrer to other sites, and HSTS on a trusted certificate.
func (w *web) headers(next http.Handler) http.Handler {
	const csp = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data: blob:; " +
		"connect-src 'self'; font-src 'self'; manifest-src 'self'; worker-src 'self'; object-src 'none'; " +
		"base-uri 'none'; form-action 'self'; frame-ancestors 'none'"
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		h := rw.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin") // "no-referrer" would make forms send Origin: null
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		// The microphone is the workspace's own, for dictation (Settings → Voice).
		h.Set("Permissions-Policy", "camera=(), microphone=(self), geolocation=(), payment=()")
		if w.trusted {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		next.ServeHTTP(rw, r)
	})
}

// page is what every page's template gets.
type page struct {
	Lang    string
	Title   string
	Nav     string // "settings": a page of the shell (layout.html); "" a bare one
	Tab     string // the settings tab
	View    string // a form within the tab
	CSRF    string
	User    string
	Version string // of the static files, for the browser's cache (assetVersion)
	Build   string // eriphe-core's version
	Updates updateNotice
	Attn    attention // the settings' entries that need a look
	Waiting int       // what waits in « À valider », beside its entry in the settings
	Data    any
}

// attention marks the settings' entries where something is wrong: a tool
// in error, an AI account whose key was refused.
type attention struct {
	Tools  bool
	Agents bool
}

func (w *web) attention() attention {
	var a attention
	m := w.c.conf()
	for name := range m.Servers {
		if u := w.c.pool.get(name); u != nil {
			if status, _, _ := u.snapshot(); status == statusError {
				a.Tools = true
				break
			}
		}
	}
	for name := range m.Providers {
		if h := w.c.providerHealth(name); h != nil && h.Cause == causeAuth {
			a.Agents = true
			break
		}
	}
	return a
}

// updateNotice is what runs behind its latest version (updates.go), for
// the discreet marks of the navigation and the account.
type updateNotice struct {
	Core    string // eriphe-core's latest version, when this one is behind
	Devices bool   // a machine is behind
}

func (w *web) updateNotice() updateNotice {
	var n updateNotice
	// A pinned machine is not behind: it stays where it was put.
	if latest := w.c.updates.version("eriphe-core"); w.c.updates.behind("eriphe-core", version) {
		if pin := w.c.coreUpdater().Pin; pin == "" || pinAllows(pin, latest) {
			n.Core = latest
		}
	}
	devices, _ := w.c.store.devices()
	for _, row := range devices {
		info := parseInfo(row)
		if pin := info.Update.Pin; pin != "" && !pinAllows(pin, w.c.updates.version("eriphe-device")) {
			continue
		}
		if w.c.updates.behind("eriphe-device", info.Version) {
			n.Devices = true
			break
		}
	}
	return n
}

// render executes a page, or one of its templates (a fragment for htmx).
func (w *web) render(rw http.ResponseWriter, r *http.Request, s *session, name, block string, p page) {
	pt, ok := w.pages[name]
	if !ok {
		http.Error(rw, "no page "+name, http.StatusInternalServerError)
		return
	}
	p.Lang = w.lang(r)
	p.Version = assetVersion()
	p.Build = version
	if block == "" {
		p.Updates = w.updateNotice()
		if p.Nav == "settings" {
			p.Waiting = w.approvalCount() // web_activity.go
		}
		if p.Nav == "settings" {
			p.Attn = w.attention()
		}
	}
	if u := w.c.conf().User; u != unnamedUser {
		p.User = u
	}
	if s != nil {
		p.CSRF = s.CSRF
	}
	t, err := pt.in(p.Lang)
	if err == nil {
		if block == "" {
			block = "layout"
		}
		var buf bytes.Buffer
		if err = t.ExecuteTemplate(&buf, block, p); err == nil {
			rw.Header().Set("Content-Type", "text/html; charset=utf-8")
			rw.Header().Set("Cache-Control", "no-store")
			buf.WriteTo(rw)
			return
		}
	}
	log.Printf("web: %s/%s: %v", name, block, err)
	http.Error(rw, "template error", http.StatusInternalServerError)
}

// fragment renders a named template of a page to a string, for the event stream.
func (w *web) fragment(lang, name, block string, data any) (string, error) {
	pt, ok := w.pages[name]
	if !ok {
		return "", fmt.Errorf("no page %s", name)
	}
	t, err := pt.in(lang)
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	err = t.ExecuteTemplate(&buf, block, data)
	return buf.String(), err
}

// lang is the request's language: the browser's own choice (Settings),
// else web.lang, else the browser's language: French when it prefers
// French, English when it prefers another one.
func (w *web) lang(r *http.Request) string {
	if c, err := r.Cookie("lang"); err == nil && (c.Value == "fr" || c.Value == "en") {
		return c.Value
	}
	if w.langSet {
		return w.cfg.Lang
	}
	return acceptLang(r.Header.Get("Accept-Language"), w.cfg.Lang)
}

// acceptLang is fr when an Accept-Language header's first language is
// French, en when it is another one, and def when it names none.
func acceptLang(h, def string) string {
	first, _, _ := strings.Cut(h, ",")
	first, _, _ = strings.Cut(first, ";")
	first = strings.ToLower(strings.TrimSpace(first))
	switch {
	case first == "" || first == "*":
		return def
	case first == "fr" || strings.HasPrefix(first, "fr-"):
		return "fr"
	}
	return "en"
}

// serveWeb starts the workspace's HTTPS listener.
func (c *core) serveWeb(cfg *Config) error {
	w, err := newWeb(c, *cfg.Web)
	if err != nil {
		return err
	}
	cert, err := w.certificate(cfg)
	if err != nil {
		return fmt.Errorf("certificate: %w", err)
	}
	if si := w.signin(); si.cfg.mode() != modePassword {
		log.Printf("web: sign-in: %s (eriphe-core auth reset goes back to the password)", si.cfg.mode())
	}
	if code := w.setupCode(); code != "" {
		log.Printf("web: no password yet: open https://%s/setup with the setup code %s", w.cfg.Listen, code)
	}
	handler := w.routes()
	go w.followWaiting(nil) // push notifications of what waits for the user (web_push.go)
	go c.followRoutes(nil)  // the next device for what was not seen (route_send.go)
	if c.remote != nil {
		// The same workspace on the tailnet, once remote access is on (remote.go).
		c.remote.setWorkspace(tailnetHandler(c.remote.name, handler))
		c.remote.boot()
	}
	srv := &http.Server{
		Addr:              w.cfg.Listen,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}},
		ErrorLog:          log.New(tlsNoise{}, "", 0),
	}
	log.Printf("web: workspace on https://%s", w.cfg.Listen)
	return srv.ListenAndServeTLS("", "")
}

// tlsNoise drops the handshake errors of browsers that do not trust the
// self-signed certificate yet, and logs the rest.
type tlsNoise struct{}

func (tlsNoise) Write(p []byte) (int, error) {
	if !bytes.Contains(p, []byte("TLS handshake error")) {
		log.Printf("web: %s", bytes.TrimSpace(p))
	}
	return len(p), nil
}

// hxTrigger is the HX-Trigger header of a toast: JSON with every non-ASCII
// character escaped, since browsers read headers as Latin-1.
func hxTrigger(msg string, ok, changed bool) string {
	kind := "ok"
	if !ok {
		kind = "error"
	}
	v := map[string]any{"toast": map[string]string{"message": msg, "kind": kind}}
	if changed {
		v["data-changed"] = true
	}
	return hxEvents(v)
}

// hxEvents is an HX-Trigger header of events and their details, every
// non-ASCII character escaped.
func hxEvents(v map[string]any) string {
	raw, _ := json.Marshal(v)
	var b strings.Builder
	for _, r := range string(raw) {
		switch {
		case r < 0x80:
			b.WriteRune(r)
		case r > 0xFFFF:
			r1, r2 := utf16.EncodeRune(r)
			fmt.Fprintf(&b, `\u%04x\u%04x`, r1, r2)
		default:
			fmt.Fprintf(&b, `\u%04x`, r)
		}
	}
	return b.String()
}
