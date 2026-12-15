package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sync"
	"time"
)

// A connection's tokens, minted by eriphe-core from its refresh token
// (connections.go), for what borrows them: a remote server on the
// connection, an access (lent_access.go). The refresh token never leaves
// eriphe-core: only the short token minted from it does.
//
// One refresh at a time per connection, all of them through here, the
// connection's check too: a provider that rotates its refresh tokens gives
// a new one at each refresh, and the old one then fails. The new one is
// kept in the vault before any token is handed out. The token lent (the
// access token, or the ID token, as the provider's Lends says) is kept
// until shortly before it ends.

// tokenEarly is how long before its end a token is minted again.
const tokenEarly = time.Minute

// Why a refresh did not give a token, beside the provider out of reach.
var (
	errTokenRevoked   = errors.New(lapsedRevoked)
	errTokenBadClient = errors.New(lapsedBadClient)
	errTokenUnread    = errors.New(lapsedNoToken)
)

// mintedToken is a token minted, kept until it ends.
type mintedToken struct {
	value string
	ends  time.Time
}

// connTokens are the connections' tokens, and a lock each.
type connTokens struct {
	mu     sync.Mutex
	locks  map[string]*sync.Mutex
	kept   map[string]mintedToken
	failed map[string]failedMint // the provider out of reach, a moment ago
}

// failedMint is a refresh that could not reach its provider: the requests
// that follow at once get its error, rather than each waiting its turn.
type failedMint struct {
	at  time.Time
	err error
}

// mintPause is how long a failure to reach a provider is answered as is.
const mintPause = 5 * time.Second

func (t *connTokens) lock(id string) *sync.Mutex {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.locks == nil {
		t.locks, t.kept, t.failed = map[string]*sync.Mutex{}, map[string]mintedToken{}, map[string]failedMint{}
	}
	if t.locks[id] == nil {
		t.locks[id] = &sync.Mutex{}
	}
	return t.locks[id]
}

func (t *connTokens) get(id string, now time.Time) (string, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	m, ok := t.kept[id]
	return m.value, ok && now.Add(tokenEarly).Before(m.ends)
}

func (t *connTokens) put(id string, m mintedToken) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.kept[id] = m
}

func (t *connTokens) forget(id string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.kept, id)
	delete(t.failed, id)
}

func (t *connTokens) fail(id string, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.failed[id] = failedMint{time.Now(), err}
}

func (t *connTokens) recentFailure(id string, now time.Time) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if f, ok := t.failed[id]; ok && now.Sub(f.at) < mintPause {
		return f.err
	}
	return nil
}

// signInToken is the token a connection lends, minted when the one kept
// ends; fresh mints one whatever is kept (the connection's check, which
// marks it). A lend refused lapses the connection at once: the user is told
// now, not at the next check.
func (c *core) signInToken(ctx context.Context, cn connection, fresh bool) (string, error) {
	tok, err := c.mintSignIn(ctx, cn, fresh)
	if !fresh && (errors.Is(err, errTokenRevoked) || errors.Is(err, errTokenBadClient)) {
		c.markConnection(cn.ID, err.Error())
	}
	return tok, err
}

func (c *core) mintSignIn(ctx context.Context, cn connection, fresh bool) (string, error) {
	p := signInProviderOf(cn.Provider)
	if p == nil {
		return "", errors.New("no such provider")
	}
	l := c.connTok.lock(cn.ID)
	l.Lock()
	defer l.Unlock()
	if v, ok := c.connTok.get(cn.ID, time.Now()); ok && !fresh {
		return v, nil
	}
	if err := c.connTok.recentFailure(cn.ID, time.Now()); err != nil && !fresh {
		return "", err
	}
	v := currentVault()
	if v == nil {
		return "", errNoVault
	}
	raw, err := readSecret(vaultPrefix + cn.Secret)
	if err != nil {
		return "", errTokenUnread
	}
	var tok lentToken
	if json.Unmarshal([]byte(raw), &tok) != nil || tok.RefreshToken == "" {
		return "", errTokenUnread
	}
	endpoint, err := p.endpoint(ctx)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	ans, err := tokenCall(ctx, signInHTTP, cmpOr(endpoint.TokenURL, tok.TokenURL), url.Values{"grant_type": {"refresh_token"},
		"refresh_token": {tok.RefreshToken}, "client_id": {tok.ClientID}, "client_secret": {tok.ClientSecret}})
	switch {
	case err != nil:
		c.connTok.fail(cn.ID, err)
		return "", err // out of reach
	case ans.Error == "invalid_grant":
		c.connTok.forget(cn.ID)
		return "", errTokenRevoked
	case ans.Error == "invalid_client" || ans.Error == "unauthorized_client" || ans.Error == "deleted_client":
		c.connTok.forget(cn.ID)
		return "", errTokenBadClient
	case ans.Error != "":
		return "", fmt.Errorf("%s refused a refresh: %s", p.Label, ans.Error)
	}
	// A sign-in again meanwhile wrote a newer grant: kept, not overwritten.
	if now, _ := readSecret(vaultPrefix + cn.Secret); ans.Refresh != "" && ans.Refresh != tok.RefreshToken && now == raw {
		tok.RefreshToken = ans.Refresh
		kept, _ := json.Marshal(tok)
		if err := v.set(cn.Secret, string(kept)); err != nil {
			return "", fmt.Errorf("keeping the new refresh token: %w", err)
		}
	}
	m := mintedToken{value: ans.Access, ends: time.Now().Add(time.Duration(ans.ExpiresIn) * time.Second)}
	if ans.ExpiresIn <= 0 {
		m.ends = time.Now().Add(5 * time.Minute)
	}
	if p.Lends == tokenID {
		m.value, m.ends = ans.ID, jwtEnds(ans.ID)
	}
	if m.value == "" {
		return "", fmt.Errorf("%s gave no %s token on a refresh", p.Label, cmpOr(p.Lends, tokenAccess))
	}
	c.connTok.put(cn.ID, m)
	return m.value, nil
}

// jwtEnds is when a JSON Web Token ends (its exp), now if it says none. It
// came straight from the provider's token endpoint over TLS.
func jwtEnds(token string) time.Time {
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if jwtClaims(token, &claims) != nil || claims.Exp == 0 {
		return time.Now()
	}
	return time.Unix(claims.Exp, 0)
}

// connectionWho says who a connection's token is, for its test: the
// identity and the groups its ID token names, never the token.
func (c *core) connectionWho(ctx context.Context, cn connection) (who string, groups []string, err error) {
	tok, err := c.signInToken(ctx, cn, true)
	if err != nil {
		return "", nil, err
	}
	var claims struct {
		Email  string   `json:"email"`
		Sub    string   `json:"sub"`
		Groups []string `json:"groups"`
	}
	if jwtClaims(tok, &claims) != nil {
		return cn.Identity, nil, nil // an access token that is no JWT: it works
	}
	return cmpOr(claims.Email, claims.Sub), claims.Groups, nil
}
