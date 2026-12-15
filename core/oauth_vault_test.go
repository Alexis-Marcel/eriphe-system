package main

import (
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/oauth2"
)

// A server's token is in the vault, as a connection of its own: never in
// the store's tables, never listed with the accounts, never collected.
func TestServerTokenInTheVault(t *testing.T) {
	v := withTestVault(t)
	store, err := openStore(filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := &oauth2.Config{ClientID: "c", Endpoint: oauth2.Endpoint{TokenURL: "https://as.example.org/token"}, Scopes: []string{"read"}}
	if err := store.saveOAuthToken("docs", cfg, &oauth2.Token{AccessToken: "the-access", RefreshToken: "the-refresh"}); err != nil {
		t.Fatal(err)
	}
	got, tok, err := store.oauthToken("docs")
	if err != nil || tok.RefreshToken != "the-refresh" || got.Endpoint.TokenURL != cfg.Endpoint.TokenURL || got.Scopes[0] != "read" {
		t.Fatalf("read back %+v %+v %v", got, tok, err)
	}
	var dump strings.Builder
	for _, table := range []string{"connections", "oauth_tokens", "kv"} {
		rows, _ := store.db.Query(`SELECT * FROM ` + table)
		cols, _ := rows.Columns()
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			rows.Scan(ptrs...)
			for _, x := range vals {
				if s, ok := x.(string); ok {
					dump.WriteString(s)
				}
			}
		}
		rows.Close()
	}
	if strings.Contains(dump.String(), "the-refresh") || strings.Contains(dump.String(), "the-access") {
		t.Fatal("a token is in the store's tables")
	}
	c := newCore(&Config{}, store)
	if len(c.connections()) != 0 {
		t.Fatal("a server's token is listed with the accounts")
	}
	cn, _ := store.serverConnection("docs")
	c.collectConnectionSecrets()
	if _, err := v.get(cn.Secret); err != nil {
		t.Fatal("a server's token was collected")
	}
	// Renamed, then removed: it follows, then it is gone from the vault.
	store.moveOAuth("docs", "docs-2")
	if _, tok, _ := store.oauthToken("docs-2"); tok == nil || tok.RefreshToken != "the-refresh" {
		t.Fatal("not moved")
	}
	if _, tok, _ := store.oauthToken("docs"); tok != nil {
		t.Fatal("still under the old name")
	}
	store.forgetOAuth("docs-2")
	if _, err := v.get(cn.Secret); err == nil {
		t.Fatal("the token stayed in the vault")
	}
}

// A token an older eriphe-core kept in its store moves to the vault.
func TestServerTokensConverted(t *testing.T) {
	withTestVault(t)
	store, err := openStore(filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	store.db.Exec(`INSERT INTO oauth_tokens (server, client, token, updated) VALUES ('notion', '{"client_id":"c","token_url":"https://as.example.org/token","auth_style":1}', '{"access_token":"a","refresh_token":"r"}', 1),
		('broken', 'not json', 'x', 1)`)
	store.convertOAuthTokens()
	cfg, tok, err := store.oauthToken("notion")
	if err != nil || tok == nil || tok.RefreshToken != "r" || cfg.ClientID != "c" || cfg.Endpoint.AuthStyle != oauth2.AuthStyleInParams {
		t.Fatalf("converted %+v %+v %v", cfg, tok, err)
	}
	var n int
	store.db.QueryRow(`SELECT COUNT(*) FROM oauth_tokens`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d rows left in the store", n)
	}
	if _, tok, _ := store.oauthToken("broken"); tok != nil {
		t.Fatal("an unreadable token was kept")
	}
}
