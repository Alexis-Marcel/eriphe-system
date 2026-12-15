package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// Providers the user declares: any OpenID Connect provider an account signs
// in at, given as data in Settings → Tools (web_signin_declared.go), so that
// a connection to it lends its token to what needs it (connection_tokens.go).
// Its endpoints are read from its issuer's discovery document; its client is
// the one registered there, with a secret or public (PKCE alone); it sends
// the browser back to the workspace, or to the redirect registered there,
// such as a loopback address a command-line tool of the same client uses,
// whose address is then pasted (web_connections.go).
//
// Nothing names a provider here: a declared provider is a row of
// sign_in_providers, its client secret in the vault.

const signInDeclaredSchema = `CREATE TABLE IF NOT EXISTS sign_in_providers (
  name TEXT PRIMARY KEY, spec TEXT NOT NULL, created INTEGER NOT NULL);`

func init() { extraSchema = append(extraSchema, signInDeclaredSchema) }

// declaredProvider is a provider as the user declares it.
type declaredProvider struct {
	Label    string `json:"label"`
	Issuer   string `json:"issuer"`
	ClientID string `json:"client_id"`
	// Secret: its client has a secret, kept in the vault (declaredSecret).
	Secret bool `json:"secret,omitempty"`
	// Redirect is the redirect registered at the provider; "" for the
	// workspace's own callback.
	Redirect string `json:"redirect,omitempty"`
	// Scopes are asked beside openid, email and offline_access.
	Scopes []string `json:"scopes,omitempty"`
	// Lends is the token a connection lends: tokenID (default) or tokenAccess.
	Lends string `json:"lends,omitempty"`
	// Params are more parameters of the authorization request, as the
	// provider documents them (access_type=offline prompt=consent).
	Params map[string]string `json:"params,omitempty"`
}

// declaredScopes are asked of every declared provider: who the account is,
// and a refresh token.
var declaredScopes = []string{oidc.ScopeOpenID, "email", oidc.ScopeOfflineAccess}

var declaredName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,30}$`)

// declaredSecret is the vault name of a declared provider's client secret.
func declaredSecret(name string) string { return "idp." + name + ".secret" }

// declared are the providers the user declared, by name, as loaded.
var declaredSet = struct {
	sync.RWMutex
	m map[string]declaredProvider
}{m: map[string]declaredProvider{}}

// loadDeclaredProviders reads them from the store, at start.
func (c *core) loadDeclaredProviders() {
	rows, err := c.store.db.Query(`SELECT name, spec FROM sign_in_providers`)
	if err != nil {
		return
	}
	defer rows.Close()
	m := map[string]declaredProvider{}
	for rows.Next() {
		var name, spec string
		var d declaredProvider
		if rows.Scan(&name, &spec) == nil && json.Unmarshal([]byte(spec), &d) == nil {
			m[name] = d
		}
	}
	declaredSet.Lock()
	declaredSet.m = m
	declaredSet.Unlock()
}

// declaredProviders are the declared providers' names, sorted.
func declaredProviders() []string {
	declaredSet.RLock()
	defer declaredSet.RUnlock()
	return slices.Sorted(maps.Keys(declaredSet.m))
}

// declaredOf is a declared provider as declared.
func declaredOf(name string) (declaredProvider, bool) {
	declaredSet.RLock()
	defer declaredSet.RUnlock()
	d, ok := declaredSet.m[name]
	return d, ok
}

// signInProviderOf finds a provider by name: one built in, or one the user
// declared; nil for none.
func signInProviderOf(name string) *signInProvider {
	if p := signInProviders[name]; p != nil {
		return p
	}
	d, ok := declaredOf(name)
	if !ok {
		return nil
	}
	return d.provider(name)
}

// provider is a declared provider as a signInProvider.
func (d declaredProvider) provider(name string) *signInProvider {
	scopes := slices.Clone(declaredScopes)
	for _, s := range d.Scopes {
		if !slices.Contains(scopes, s) {
			scopes = append(scopes, s)
		}
	}
	return &signInProvider{Name: name, Label: d.Label, Scopes: scopes, Issuer: d.Issuer, ClientID: d.ClientID,
		Public: !d.Secret, RedirectURI: d.Redirect, Lends: cmpOr(d.Lends, tokenID), Declared: true, AuthParams: maps.Clone(d.Params)}
}

// askedScopes are the scopes a sign-in asks: a declared provider is not
// asked offline_access when its discovery lists the scopes it takes and
// that is not one (Google's: it gives refresh tokens on a parameter, which
// the declaration's params carry).
func (p *signInProvider) askedScopes(ctx context.Context) []string {
	out := slices.Clone(p.Scopes)
	if !p.Declared {
		return out
	}
	if d := p.discovered(ctx); d.err == nil && len(d.scopes) > 0 && !slices.Contains(d.scopes, oidc.ScopeOfflineAccess) {
		out = slices.DeleteFunc(out, func(s string) bool { return s == oidc.ScopeOfflineAccess })
	}
	return out
}

// check checks a declaration as typed.
var declaredParam = regexp.MustCompile(`^[a-z_]{1,40}$`)

// signInOwnParams are those of the authorization request the sign-in sets.
var signInOwnParams = []string{"client_id", "redirect_uri", "response_type", "scope", "state", "code_challenge", "code_challenge_method", "nonce", "login_hint"}

// declaredReserved are names a declared provider cannot take: its pages'
// own routes (/settings/signins/new, /settings/signins/test).
var declaredReserved = []string{"new", "test"}

func (d *declaredProvider) check(name string) error {
	d.Label, d.Issuer, d.ClientID = strings.TrimSpace(d.Label), strings.TrimRight(strings.TrimSpace(d.Issuer), "/"), strings.TrimSpace(d.ClientID)
	d.Redirect = strings.TrimSpace(d.Redirect)
	bad := func(key, arg string, err error) error { return &catalogError{http.StatusBadRequest, key, arg, err} }
	switch {
	case !declaredName.MatchString(name) || signInProviders[name] != nil || slices.Contains(declaredReserved, name):
		return bad("idp.err.name", name, fmt.Errorf("%q is not a free name: lowercase letters, digits and dashes", name))
	case d.Label == "":
		return bad("idp.err.label", "", errors.New("a name to show is needed"))
	case d.ClientID == "" || strings.ContainsAny(d.ClientID, " \t\r\n\"'<>"):
		return bad("idp.err.client", "", errors.New("the client id is needed"))
	case d.Lends != "" && d.Lends != tokenID && d.Lends != tokenAccess:
		return bad("idp.err.lends", d.Lends, fmt.Errorf("a connection lends its %s or %s token", tokenID, tokenAccess))
	}
	if u, err := url.Parse(d.Issuer); err != nil || u.Scheme != "https" || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return bad("idp.err.issuer", d.Issuer, errors.New("the issuer is an https address"))
	}
	if d.Redirect != "" {
		u, err := url.Parse(d.Redirect)
		loopback := err == nil && u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1")
		if err != nil || u.Host == "" || u.Fragment != "" || !loopback && u.Scheme != "https" {
			return bad("idp.err.redirect", d.Redirect, errors.New("the redirect is a loopback http address or an https one"))
		}
	}
	var scopes []string
	for _, s := range d.Scopes {
		if s = strings.TrimSpace(s); s != "" && !slices.Contains(scopes, s) && !slices.Contains(declaredScopes, s) {
			if strings.ContainsAny(s, " \t\r\n\"'<>") {
				return bad("idp.err.scope", s, fmt.Errorf("%q is not a scope", s))
			}
			scopes = append(scopes, s)
		}
	}
	d.Scopes = scopes
	for k, v := range d.Params {
		// What the sign-in itself sets is not the declaration's.
		if !declaredParam.MatchString(k) || strings.ContainsAny(v, " \t\r\n") || slices.Contains(signInOwnParams, k) {
			return bad("idp.err.param", k, fmt.Errorf("%q is not a parameter it may set", k))
		}
	}
	return nil
}

// putDeclared keeps a declaration, and its client secret when one is typed
// ("" keeps the one kept, or none). A provider that still has a
// connection keeps its client: the connection's token was given to it.
func (c *core) putDeclared(name string, d declaredProvider, secret string) error {
	if err := d.check(name); err != nil {
		return err
	}
	v := currentVault()
	if v == nil {
		return &catalogError{http.StatusServiceUnavailable, "accounts.novault", "", errNoVault}
	}
	was, had := declaredOf(name)
	if !had && (c.minters[name] != nil || len(c.connectionsAt(name)) > 0) {
		// Another provider's (GitHub's app): removing this one would take its accounts.
		return &catalogError{http.StatusBadRequest, "idp.err.name", name, fmt.Errorf("%q is another provider's", name)}
	}
	if had && was.ClientID != d.ClientID && len(c.connectionsAt(name)) > 0 {
		return &catalogError{http.StatusConflict, "idp.err.inuse", "", errors.New("its accounts were connected with the other client: remove them first")}
	}
	switch {
	case secret != "":
		if err := v.set(declaredSecret(name), secret); err != nil {
			return err
		}
		d.Secret = true
	case had:
		d.Secret = was.Secret
	}
	raw, _ := json.Marshal(d)
	if _, err := c.store.db.Exec(`INSERT INTO sign_in_providers (name, spec, created) VALUES (?, ?, ?)
		ON CONFLICT (name) DO UPDATE SET spec = excluded.spec`, name, string(raw), time.Now().Unix()); err != nil {
		return err
	}
	c.loadDeclaredProviders()
	forgetDiscovery(d.Issuer)
	if had { // an issuer or a token lent changed: nothing minted before is lent again
		forgetDiscovery(was.Issuer)
		for _, cn := range c.connectionsAt(name) {
			c.connTok.forget(cn.ID)
		}
	}
	log.Printf("connections: a provider was declared")
	return nil
}

// dropDeclared removes a declaration, its accounts first.
func (c *core) dropDeclared(ctx context.Context, name string) error {
	if _, ok := declaredOf(name); !ok {
		return &catalogError{http.StatusNotFound, "", "", errors.New("no such provider")}
	}
	for _, cn := range c.connectionsAt(name) {
		if err := c.removeConnection(ctx, name, cn.Identity); err != nil {
			return err
		}
	}
	if v := currentVault(); v != nil {
		v.remove(declaredSecret(name))
	}
	if _, err := c.store.db.Exec(`DELETE FROM sign_in_providers WHERE name = ?`, name); err != nil {
		return err
	}
	c.loadDeclaredProviders()
	return nil
}

// client is the provider's client: the user's app for one built in
// (connection_apps.go), the client declared for the others.
func (p *signInProvider) client() (oauthApp, error) {
	if !p.Declared {
		return appClient(p)
	}
	app := oauthApp{ID: p.ClientID}
	if !p.Public {
		s, err := readSecret(vaultPrefix + declaredSecret(p.Name))
		if err != nil {
			return oauthApp{}, err
		}
		app.Secret = s
	}
	return app, nil
}

// Discovery.

// discoveryTTL is how long a provider's discovery is kept.
const discoveryTTL = time.Hour

// discoveredProvider is what an issuer's discovery document says.
type discoveredProvider struct {
	endpoint oauth2.Endpoint
	revoke   string
	grants   []string
	scopes   []string // those it takes, when it says
	at       time.Time
	err      error
}

var discoveries = struct {
	sync.Mutex
	m map[string]discoveredProvider
}{m: map[string]discoveredProvider{}}

func forgetDiscovery(issuer string) {
	discoveries.Lock()
	delete(discoveries.m, issuer)
	discoveries.Unlock()
}

// discoverIssuer reads an issuer's discovery document; go-oidc checks that the
// issuer it names is the one asked.
func discoverIssuer(ctx context.Context, issuer string) discoveredProvider {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	p, err := oidc.NewProvider(oidc.ClientContext(ctx, signInHTTP), issuer)
	if err != nil {
		return discoveredProvider{err: fmt.Errorf("the provider's discovery at %s: %w", issuer, err), at: time.Now()}
	}
	var extra struct {
		Revoke string   `json:"revocation_endpoint"`
		Grants []string `json:"grant_types_supported"`
		Scopes []string `json:"scopes_supported"`
	}
	p.Claims(&extra)
	return discoveredProvider{endpoint: p.Endpoint(), revoke: extra.Revoke, grants: extra.Grants, scopes: extra.Scopes, at: time.Now()}
}

// discovered is the declared provider's discovery, read again after
// discoveryTTL (a failure, after a minute).
func (p *signInProvider) discovered(ctx context.Context) discoveredProvider {
	discoveries.Lock()
	d, ok := discoveries.m[p.Issuer]
	discoveries.Unlock()
	if ok && (d.err == nil && time.Since(d.at) < discoveryTTL || d.err != nil && time.Since(d.at) < time.Minute) {
		return d
	}
	d = discoverIssuer(ctx, p.Issuer)
	discoveries.Lock()
	discoveries.m[p.Issuer] = d
	discoveries.Unlock()
	return d
}

// endpoint is where the provider authorizes and gives tokens. A public
// client sends its id in the form, a declared one with a secret as the
// provider takes it.
func (p *signInProvider) endpoint(ctx context.Context) (oauth2.Endpoint, error) {
	if !p.Declared {
		return p.Endpoint, nil
	}
	d := p.discovered(ctx)
	if d.err != nil {
		return oauth2.Endpoint{}, d.err
	}
	e := d.endpoint
	if p.Public {
		e.AuthStyle = oauth2.AuthStyleInParams
	}
	return e, nil
}
