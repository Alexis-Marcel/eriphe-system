package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeIssuer is an OpenID Connect provider no code knows, declared by the
// user: discovery, a public client with PKCE, refresh tokens that rotate at
// each use (the old one then refused), ID tokens of five minutes.
type fakeOIDC struct {
	srv *httptest.Server

	mu         sync.Mutex
	challenge  string
	refresh    string // the one refresh token that works
	refreshes  int
	grants     []string
	scopes     []string // scopes_supported, if it says
	secret     string   // the client secret it wants, "" for a public client
	sentSecret bool     // a client_secret was sent
}

func newFakeOIDC(t *testing.T) *fakeOIDC {
	f := &fakeOIDC{grants: []string{"authorization_code_with_pkce", "refresh_tokens"}}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/.well-known/openid-configuration" {
			json.NewEncoder(w).Encode(map[string]any{"issuer": f.srv.URL, "authorization_endpoint": f.srv.URL + "/auth",
				"token_endpoint": f.srv.URL + "/token", "jwks_uri": f.srv.URL + "/jwks", "revocation_endpoint": f.srv.URL + "/revoke",
				"grant_types_supported": f.grants, "response_types_supported": []string{"code"}, "scopes_supported": f.scopes})
			return
		}
		r.ParseForm()
		q := r.PostForm
		f.sentSecret = f.sentSecret || q.Has("client_secret")
		refuse := func(code string) {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": code})
		}
		if q.Get("client_id") != "the-client" || q.Get("client_secret") != f.secret {
			refuse("invalid_client")
			return
		}
		switch q.Get("grant_type") {
		case "authorization_code":
			sum := sha256.Sum256([]byte(q.Get("code_verifier")))
			if q.Get("code") != "the-code" || q.Get("redirect_uri") != "http://localhost:8000" || base64.RawURLEncoding.EncodeToString(sum[:]) != f.challenge {
				refuse("invalid_grant")
				return
			}
			f.refresh = "r0"
			json.NewEncoder(w).Encode(map[string]any{"access_token": "at", "refresh_token": f.refresh, "token_type": "Bearer",
				"expires_in": 300, "scope": "openid email offline_access groups", "id_token": oidcToken("sam@example.org", 300)})
		case "refresh_token":
			if q.Get("refresh_token") != f.refresh || f.refresh == "" {
				refuse("invalid_grant")
				return
			}
			f.refreshes++
			f.refresh = fmt.Sprintf("r%d", f.refreshes)
			json.NewEncoder(w).Encode(map[string]any{"access_token": "at", "refresh_token": f.refresh, "token_type": "Bearer",
				"expires_in": 300, "id_token": oidcToken("sam@example.org", 300)})
		default:
			refuse("unsupported_grant_type")
		}
	}))
	t.Cleanup(f.srv.Close)
	old := signInHTTP
	signInHTTP = f.srv.Client()
	t.Cleanup(func() { signInHTTP = old })
	t.Cleanup(func() { forgetDiscovery(f.srv.URL) })
	return f
}

// oidcToken is an ID token as a token endpoint gives it, ending in ttl
// seconds (its signature is not checked: it comes straight from there).
func oidcToken(email string, ttl int64) string {
	claims, _ := json.Marshal(map[string]any{"iss": "https://id.example.org", "email": email, "sub": "u-1",
		"groups": []string{"Engineering", "Ops"}, "exp": time.Now().Unix() + ttl})
	return "eyJhbGciOiJSUzI1NiJ9." + base64.RawURLEncoding.EncodeToString(claims) + ".c2ln"
}

func (f *fakeOIDC) refreshToken() string { f.mu.Lock(); defer f.mu.Unlock(); return f.refresh }

// declaredCore is a core with a vault and the fake provider declared as
// "company", a public client on a loopback redirect.
func declaredCore(t *testing.T, f *fakeOIDC) *core {
	t.Helper()
	c := newDynamicCore(t, nil).core
	t.Cleanup(func() { declaredSet.Lock(); declaredSet.m = map[string]declaredProvider{}; declaredSet.Unlock() })
	if err := c.putDeclared("company", declaredProvider{Label: "Company", Issuer: f.srv.URL + "/", ClientID: "the-client",
		Redirect: "http://localhost:8000", Scopes: []string{"groups", "openid"}}, ""); err != nil {
		t.Fatal(err)
	}
	return c
}

// signInDeclared connects sam@example.org at the declared provider, as
// the workspace's paste step does.
func signInDeclared(t *testing.T, c *core, f *fakeOIDC) connection {
	t.Helper()
	authURL, err := c.startAccountSignIn(connectAsk{Provider: "company", Origin: "https://eriphe.example.org", Binding: "b"})
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(authURL)
	q := u.Query()
	if !strings.HasPrefix(authURL, f.srv.URL+"/auth?") || q.Get("redirect_uri") != "http://localhost:8000" || !strings.HasPrefix(q.Get("scope"), "openid email offline_access") ||
		q.Get("code_challenge_method") != "S256" || q.Get("client_id") != "the-client" || q.Has("access_type") {
		t.Fatalf("auth URL %s", authURL)
	}
	f.mu.Lock()
	f.challenge = q.Get("code_challenge")
	f.mu.Unlock()
	res, err := c.finishAccountSignIn(context.Background(), "https://eriphe.example.org", q.Get("state"), "the-code", "", "b")
	if err != nil || res.Identity != "sam@example.org" || res.Provider != "company" {
		t.Fatalf("finish: %+v %v", res, err)
	}
	cn, ok := c.connectionOf("company", "sam@example.org")
	if !ok {
		t.Fatal("no connection kept")
	}
	return cn
}

// A provider declared as data, whatever it is: checked as typed, found by
// its name, its endpoints read from its discovery.
func TestDeclaredProviderChecked(t *testing.T) {
	f := newFakeOIDC(t)
	c := declaredCore(t, f)
	for _, bad := range []struct {
		name string
		d    declaredProvider
		key  string
	}{
		{"google", declaredProvider{Label: "G", Issuer: "https://id.example.org", ClientID: "c"}, "idp.err.name"},
		{"Bad Name", declaredProvider{Label: "G", Issuer: "https://id.example.org", ClientID: "c"}, "idp.err.name"},
		{"x", declaredProvider{Label: "X", Issuer: "http://id.example.org", ClientID: "c"}, "idp.err.issuer"},
		{"x", declaredProvider{Label: "X", Issuer: "https://id.example.org", ClientID: ""}, "idp.err.client"},
		{"x", declaredProvider{Label: "X", Issuer: "https://id.example.org", ClientID: "c", Redirect: "http://192.0.2.1:8000"}, "idp.err.redirect"},
		{"x", declaredProvider{Label: "X", Issuer: "https://id.example.org", ClientID: "c", Lends: "both"}, "idp.err.lends"},
	} {
		wantKey(t, c.putDeclared(bad.name, bad.d, ""), bad.key)
	}
	p := signInProviderOf("company")
	if p == nil || !p.Declared || !p.Public || p.Lends != tokenID || p.Label != "Company" || !p.Pasted() || p.refuses("http://192.0.2.1") != "" {
		t.Fatalf("provider %+v", p)
	}
	e, err := p.endpoint(context.Background())
	if err != nil || e.TokenURL != f.srv.URL+"/token" || e.AuthURL != f.srv.URL+"/auth" {
		t.Fatalf("endpoint %+v %v", e, err)
	}
	if lines := declaredTest("fr", discoverIssuer(context.Background(), f.srv.URL)); len(lines) != 2 || lines[1].State != "ok" {
		t.Fatalf("test %+v", lines)
	}
	f.grants = []string{"authorization_code"}
	if lines := declaredTest("fr", discoverIssuer(context.Background(), f.srv.URL)); lines[1].State != "err" {
		t.Fatalf("no refresh: %+v", lines)
	}
	// An issuer whose discovery names another is refused.
	if d := discoverIssuer(context.Background(), f.srv.URL+"/other"); d.err == nil {
		t.Fatal("another issuer taken")
	}
}

// Signed in on the provider's own loopback redirect, a public client: the
// connection keeps its refresh token, sends no secret, and lends ID tokens
// minted one refresh at a time, the rotated refresh token kept first.
func TestDeclaredConnectionMintsTokens(t *testing.T) {
	f := newFakeOIDC(t)
	c := declaredCore(t, f)
	if p := signInProviderOf("company"); p.Scopes[3] != "groups" || len(p.Scopes) != 4 {
		t.Fatalf("scopes %v", p.Scopes)
	}
	cn := signInDeclared(t, c, f)
	if f.sentSecret {
		t.Fatal("a public client sent a secret")
	}
	ctx := context.Background()
	tok, err := c.connectionToken(ctx, cn.ID, false)
	if err != nil || jwtEnds(tok).Before(time.Now().Add(4*time.Minute)) {
		t.Fatalf("token %v", err)
	}
	again, _ := c.connectionToken(ctx, cn.ID, false)
	if again != tok || f.refreshes != 1 {
		t.Fatalf("kept until it ends: %d refreshes", f.refreshes)
	}
	// Rotated: the vault holds the last one, whatever asks at once.
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Go(func() {
			if _, err := c.signInToken(ctx, cn, true); err != nil {
				errs <- err
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	raw, _ := currentVault().get(cn.Secret)
	var kept lentToken
	json.Unmarshal([]byte(raw), &kept)
	if kept.RefreshToken != f.refreshToken() || kept.ClientID != "the-client" || kept.ClientSecret != "" || f.refreshes != 9 {
		t.Fatalf("kept %+v, provider at %s after %d", kept, f.refreshToken(), f.refreshes)
	}
	who, groups, err := c.connectionWho(ctx, cn)
	if err != nil || who != "sam@example.org" || strings.Join(groups, ",") != "Engineering,Ops" {
		t.Fatalf("who %q %v %v", who, groups, err)
	}
	// Revoked at the provider: the check lapses it, no token is lent.
	f.mu.Lock()
	f.refresh = "gone"
	f.mu.Unlock()
	if why, err := c.checkConnection(ctx, cn); err != nil || why != lapsedRevoked {
		t.Fatalf("check %q %v", why, err)
	}
	if _, err := c.connectionToken(ctx, cn.ID, false); !errors.Is(err, errTokenRevoked) {
		t.Fatalf("a revoked connection lent %v", err)
	}
	// Removing the provider removes its accounts.
	if err := c.dropDeclared(ctx, "company"); err != nil || signInProviderOf("company") != nil {
		t.Fatal(err)
	}
	if _, ok := c.connectionOf("company", "sam@example.org"); ok {
		t.Fatal("its account stayed")
	}
}

// A client with a secret sends it; a provider out of reach changes nothing.
func TestDeclaredConnectionWithSecret(t *testing.T) {
	f := newFakeOIDC(t)
	f.secret = "s3cret"
	c := newDynamicCore(t, nil).core
	t.Cleanup(func() { declaredSet.Lock(); declaredSet.m = map[string]declaredProvider{}; declaredSet.Unlock() })
	if err := c.putDeclared("company", declaredProvider{Label: "Company", Issuer: f.srv.URL, ClientID: "the-client",
		Redirect: "http://localhost:8000", Lends: tokenAccess}, "s3cret"); err != nil {
		t.Fatal(err)
	}
	cn := signInDeclared(t, c, f)
	if tok, err := c.connectionToken(context.Background(), cn.ID, false); err != nil || tok != "at" {
		t.Fatalf("access token %q %v", tok, err)
	}
	f.srv.Close()
	if why, err := c.checkConnection(context.Background(), cn); err == nil || why != "" {
		t.Fatalf("out of reach: %q %v", why, err)
	}
	if got, _ := c.connectionOf("company", "sam@example.org"); got.Lapsed != "" {
		t.Fatal("lapsed while out of reach")
	}
}

// The tokens of a built-in provider's connection, as the check used to
// read them: the client the token was made with, a refresh token revoked,
// another client, nothing to refresh, a provider out of reach.
func TestBuiltInConnectionRefresh(t *testing.T) {
	f := newFakeProvider(t)
	signInProviders[f.Name] = f.signInProvider
	t.Cleanup(func() { delete(signInProviders, f.Name) })
	c := newDynamicCore(t, nil).core
	f.refreshes["gone"] = "invalid_grant"
	ctx := context.Background()
	for i, cs := range []struct {
		raw string
		why string
	}{
		{lentToken{"app-id", "app-secret", "rt", ""}.secretJSON(), ""},
		{`{"client_id":"app-id","client_secret":"app-secret","refresh_token":"gone"}`, lapsedRevoked},
		{`{"client_id":"other-app","refresh_token":"rt"}`, lapsedBadClient},
		{`{"client_id":"app-id"}`, lapsedNoToken},
		{`not json`, lapsedNoToken},
	} {
		cn, _, err := c.keepConnection(f.Name, fmt.Sprintf("sam%d@example.org", i), nil, cs.raw)
		if err != nil {
			t.Fatal(err)
		}
		if why, err := c.checkConnection(ctx, cn); err != nil || why != cs.why {
			t.Errorf("%s: %q %v, want %q", cs.raw, why, err, cs.why)
		}
	}
	cn, _ := c.connectionOf(f.Name, "sam0@example.org")
	f.srv.Close()
	if why, err := c.checkConnection(ctx, cn); err == nil || why != "" {
		t.Errorf("out of reach: %q %v", why, err)
	}
}

// A declared provider takes no name another provider answers to: not a
// built-in's, not a provider that mints (its accounts would go with it),
// not its pages' routes.
func TestDeclaredProviderNames(t *testing.T) {
	f := newFakeOIDC(t)
	c := declaredCore(t, f)
	c.minters["minted"] = &githubClient{}
	d := declaredProvider{Label: "X", Issuer: f.srv.URL, ClientID: "the-client"}
	for _, name := range []string{"google", "minted", "new", "test"} {
		wantKey(t, c.putDeclared(name, d, ""), "idp.err.name")
	}
	if _, _, err := c.keepConnection("orphan", "sam@example.org", nil, "{}"); err != nil {
		t.Fatal(err)
	}
	wantKey(t, c.putDeclared("orphan", d, ""), "idp.err.name")
}

// Changed, a provider keeps its secret when none is typed, and lends no
// token minted before.
func TestDeclaredProviderChanged(t *testing.T) {
	f := newFakeOIDC(t)
	f.secret = "s3cret"
	c := newDynamicCore(t, nil).core
	t.Cleanup(func() { declaredSet.Lock(); declaredSet.m = map[string]declaredProvider{}; declaredSet.Unlock() })
	d := declaredProvider{Label: "Company", Issuer: f.srv.URL, ClientID: "the-client", Redirect: "http://localhost:8000"}
	if err := c.putDeclared("company", d, "s3cret"); err != nil {
		t.Fatal(err)
	}
	cn := signInDeclared(t, c, f)
	idTok, err := c.connectionToken(context.Background(), cn.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	d.Lends = tokenAccess
	if err := c.putDeclared("company", d, ""); err != nil {
		t.Fatal(err)
	}
	if p := signInProviderOf("company"); p.Public || p.Lends != tokenAccess {
		t.Fatalf("changed %+v", p)
	}
	if tok, err := c.connectionToken(context.Background(), cn.ID, false); err != nil || tok == idTok || tok != "at" {
		t.Fatalf("after the change %q %v", tok, err)
	}
	d.ClientID = "another"
	wantKey(t, c.putDeclared("company", d, ""), "idp.err.inuse")
}

// A provider that takes no offline_access (its discovery says which it
// takes) is not asked it: its parameters ask the refresh token instead.
func TestDeclaredProviderParams(t *testing.T) {
	f := newFakeOIDC(t)
	f.scopes = []string{"openid", "email", "profile"}
	c := newDynamicCore(t, nil).core
	t.Cleanup(func() { declaredSet.Lock(); declaredSet.m = map[string]declaredProvider{}; declaredSet.Unlock() })
	d := declaredProvider{Label: "Cloud", Issuer: f.srv.URL, ClientID: "the-client", Redirect: "http://localhost:8000",
		Scopes: []string{"https://www.example.org/auth/cloud"}, Lends: tokenAccess, Params: map[string]string{"access_type": "offline", "prompt": "consent"}}
	if err := c.putDeclared("cloud", d, ""); err != nil {
		t.Fatal(err)
	}
	authURL, err := c.startAccountSignIn(connectAsk{Provider: "cloud", Origin: "https://eriphe.example.org", Binding: "b"})
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(authURL)
	q := u.Query()
	if q.Get("scope") != "openid email https://www.example.org/auth/cloud" || q.Get("access_type") != "offline" || q.Get("prompt") != "consent" {
		t.Fatalf("auth URL %s", authURL)
	}
	for _, bad := range []map[string]string{{"redirect_uri": "x"}, {"state": "x"}, {"Bad": "x"}, {"prompt": "a b"}} {
		d.Params = bad
		wantKey(t, c.putDeclared("cloud", d, ""), "idp.err.param")
	}
}
