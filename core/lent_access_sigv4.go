package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// An access whose requests are signed rather than carrying a token
// (Sign: sigv4, the signature AWS's APIs take). The task signs with what it
// holds, a placeholder for a key: eriphe-core reads the request's scope
// (its date, region and service) from that signature, drops it, and signs
// the request again with the real key, which never leaves eriphe-core.
//
// The real key is the access's secret ("<key id>:<secret key>"), or, with a
// connection, temporary credentials the provider's security token service
// gives for its ID token (AssumeRoleWithWebIdentity on the access's Role):
// the user's identity, from the provider the account trusts, with the
// rights of that role. They are kept until shortly before they end.
//
// The body is not read to sign it when the task's signature names its hash
// (S3's x-amz-content-sha256): that hash is signed again as it is, and the
// service checks it. Otherwise it is read, up to sigv4BodyMax. A body
// signed chunk by chunk cannot be signed again, and is refused.

const (
	signSigV4 = "sigv4"

	sigv4Algorithm = "AWS4-HMAC-SHA256"
	sigv4BodyMax   = 32 << 20
	unsignedBody   = "UNSIGNED-PAYLOAD"
	signedChunks   = "STREAMING-AWS4-HMAC-SHA256-PAYLOAD"
	stsVersion     = "2011-06-15"
)

// stsURL is the security token service asked for temporary credentials,
// through stsTransport (accessTransport when nil: public addresses only).
var (
	stsURL                         = "https://sts.amazonaws.com/"
	stsTransport http.RoundTripper = nil
)

var (
	sigv4Credential = regexp.MustCompile(`Credential=([^/,\s]+)/(\d{8})/([a-z0-9-]+)/([a-z0-9-]+)/aws4_request`)
	roleARN         = regexp.MustCompile(`^arn:[a-z-]+:iam::\d{12}:role/[\w+=,.@/-]{1,512}$`)
)

// sigv4Key is what signs: a key, and its session's token when temporary.
type sigv4Key struct {
	ID, Secret, Token string
	Ends              time.Time
}

func (a Access) signs() bool { return a.Sign == signSigV4 }

func (a Access) checkSign(name string) error {
	switch {
	case a.Sign == "":
		if a.Role != "" {
			return accessRefusal("lent.err.role", a.Role, name, "a role is for a signed access")
		}
		return nil
	case a.Sign != signSigV4:
		return fmt.Errorf("access %s: unknown signature %q", name, a.Sign)
	case a.Connection != "" && !roleARN.MatchString(a.Role):
		return accessRefusal("lent.err.role", a.Role, name, "with a connection, the role to take is an ARN: arn:aws:iam::123456789012:role/name")
	case a.Connection == "" && a.Role != "":
		return accessRefusal("lent.err.role", a.Role, name, "a role is taken with a connection's identity")
	case len(a.Rules) > 0:
		return accessRefusal("lent.err.rulesclasses", "", name, "a signed access is sorted by classes, not rules")
	}
	return nil
}

// The keys of the accesses that take a role, by access and connection.
var sigv4Keys = struct {
	sync.Mutex
	m map[string]sigv4Key
}{m: map[string]sigv4Key{}}

// signingKey is the real key of a signed access.
func (c *core) signingKey(ctx context.Context, name string, a Access) (sigv4Key, error) {
	if a.Connection == "" {
		raw, err := readSecret(a.Secret)
		if err != nil {
			return sigv4Key{}, err
		}
		id, secret, ok := strings.Cut(strings.TrimSpace(raw), ":")
		if !ok || id == "" || secret == "" {
			return sigv4Key{}, errors.New("its secret is not <key id>:<secret key>")
		}
		return sigv4Key{ID: id, Secret: secret}, nil
	}
	cacheKey := name + "\n" + a.Connection + "\n" + a.Role
	sigv4Keys.Lock()
	k, ok := sigv4Keys.m[cacheKey]
	sigv4Keys.Unlock()
	if ok && time.Now().Add(5*time.Minute).Before(k.Ends) {
		return k, nil
	}
	idToken, err := c.connectionToken(ctx, a.Connection, false)
	if err != nil {
		return sigv4Key{}, err
	}
	k, err = assumeRole(ctx, a.Role, "eriphe-"+name, idToken)
	if err != nil {
		return sigv4Key{}, err
	}
	sigv4Keys.Lock()
	sigv4Keys.m[cacheKey] = k
	sigv4Keys.Unlock()
	return k, nil
}

// assumeRole asks the security token service for a role's temporary
// credentials, for an ID token: a request it takes unsigned.
func assumeRole(ctx context.Context, role, session, idToken string) (sigv4Key, error) {
	form := url.Values{"Action": {"AssumeRoleWithWebIdentity"}, "Version": {stsVersion}, "RoleArn": {role},
		"RoleSessionName": {session}, "WebIdentityToken": {idToken}, "DurationSeconds": {"3600"}}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, stsURL, strings.NewReader(form.Encode()))
	if err != nil {
		return sigv4Key{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/xml")
	transport := stsTransport
	if transport == nil {
		transport = accessTransport
	}
	res, err := transport.RoundTrip(req)
	if err != nil {
		return sigv4Key{}, fmt.Errorf("the security token service: %w", err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	var out struct {
		Credentials struct {
			AccessKeyID     string    `xml:"AccessKeyId"`
			SecretAccessKey string    `xml:"SecretAccessKey"`
			SessionToken    string    `xml:"SessionToken"`
			Expiration      time.Time `xml:"Expiration"`
		} `xml:"AssumeRoleWithWebIdentityResult>Credentials"`
		Error struct {
			Code    string `xml:"Code"`
			Message string `xml:"Message"`
		} `xml:"Error"`
	}
	if err := xml.Unmarshal(raw, &out); err != nil || res.StatusCode != http.StatusOK {
		return sigv4Key{}, fmt.Errorf("the security token service refused the role: %d %s %s", res.StatusCode, out.Error.Code, truncate(oneLine(out.Error.Message), 200))
	}
	k := out.Credentials
	if k.AccessKeyID == "" || k.SecretAccessKey == "" {
		return sigv4Key{}, errors.New("the security token service gave no credentials")
	}
	return sigv4Key{ID: k.AccessKeyID, Secret: k.SecretAccessKey, Token: k.SessionToken, Ends: k.Expiration}, nil
}

// sigv4Scope is the scope a request was signed for: its date, region and
// service. ok is false when its key id is not the placeholder.
func sigv4Scope(auth, placeholder string) (date, region, service string, ok bool) {
	m := sigv4Credential.FindStringSubmatch(auth)
	if !strings.HasPrefix(auth, sigv4Algorithm+" ") || m == nil || m[1] != placeholder {
		return "", "", "", false
	}
	return m[2], m[3], m[4], true
}

// readBody reads a request's body, up to max, and puts it back.
func readBody(r *http.Request, max int64) ([]byte, error) {
	if r.Body == nil || r.Body == http.NoBody {
		return nil, nil
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, max+1))
	r.Body.Close()
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > max {
		return nil, fmt.Errorf("a body over %d MiB is signed by its hash (x-amz-content-sha256), not read", max>>20)
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	r.ContentLength = int64(len(raw))
	return raw, nil
}

// resign signs a request again with k, for the scope the task signed it
// for, at the time now. host is the one it goes to; uri its target.
func resign(r *http.Request, uri *url.URL, host, region, service string, k sigv4Key, now time.Time) error {
	payload := r.Header.Get("X-Amz-Content-Sha256")
	switch {
	case payload == signedChunks || strings.HasPrefix(payload, "STREAMING-AWS4-"):
		return errors.New("a body signed chunk by chunk cannot be signed again: send it unsigned (UNSIGNED-PAYLOAD) or whole")
	case payload == "":
		raw, err := readBody(r, sigv4BodyMax)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(raw)
		payload = hex.EncodeToString(sum[:])
	}
	r.Header.Del("Authorization")
	r.Header.Del("X-Amz-Security-Token")
	stamp := now.UTC().Format("20060102T150405Z")
	r.Header.Set("X-Amz-Date", stamp)
	if k.Token != "" {
		r.Header.Set("X-Amz-Security-Token", k.Token)
	}
	// What is signed: the host, and every x-amz-* header, content-type and
	// content-md5 as sent.
	headers := map[string]string{"host": host}
	for name, vs := range r.Header {
		l := strings.ToLower(name)
		if strings.HasPrefix(l, "x-amz-") || l == "content-type" || l == "content-md5" {
			for i := range vs {
				vs[i] = strings.Join(strings.Fields(vs[i]), " ")
			}
			headers[l] = strings.Join(vs, ",")
		}
	}
	names := slices.Sorted(func(yield func(string) bool) {
		for n := range headers {
			if !yield(n) {
				return
			}
		}
	})
	var canonHeaders strings.Builder
	for _, n := range names {
		canonHeaders.WriteString(n + ":" + headers[n] + "\n")
	}
	signed := strings.Join(names, ";")
	path := sigv4Escape(cmpOr(uri.Path, "/"), false)
	if service != "s3" { // every service but S3 signs its path encoded twice
		path = sigv4Escape(path, false)
	}
	canonical := strings.Join([]string{r.Method, path, sigv4Query(uri.Query()), canonHeaders.String(), signed, payload}, "\n")
	date := stamp[:8]
	scope := date + "/" + region + "/" + service + "/aws4_request"
	sum := sha256.Sum256([]byte(canonical))
	toSign := strings.Join([]string{sigv4Algorithm, stamp, scope, hex.EncodeToString(sum[:])}, "\n")
	key := hmacSHA256([]byte("AWS4"+k.Secret), date)
	for _, part := range []string{region, service, "aws4_request"} {
		key = hmacSHA256(key, part)
	}
	signature := hex.EncodeToString(hmacSHA256(key, toSign))
	r.Header.Set("Authorization", fmt.Sprintf("%s Credential=%s/%s, SignedHeaders=%s, Signature=%s", sigv4Algorithm, k.ID, scope, signed, signature))
	return nil
}

func hmacSHA256(key []byte, data string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(data))
	return h.Sum(nil)
}

// sigv4Escape encodes as SigV4 does: all but unreserved characters, and
// the slashes kept in a path.
func sigv4Escape(s string, slash bool) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case 'A' <= ch && ch <= 'Z', 'a' <= ch && ch <= 'z', '0' <= ch && ch <= '9', ch == '-', ch == '_', ch == '.', ch == '~':
			b.WriteByte(ch)
		case ch == '/' && !slash:
			b.WriteByte(ch)
		default:
			fmt.Fprintf(&b, "%%%02X", ch)
		}
	}
	return b.String()
}

// sigv4Query is a query in SigV4's canonical form: sorted by name, then
// value, both encoded.
func sigv4Query(q url.Values) string {
	var pairs [][2]string
	for k, vs := range q {
		for _, v := range vs {
			pairs = append(pairs, [2]string{sigv4Escape(k, true), sigv4Escape(v, true)})
		}
	}
	slices.SortFunc(pairs, func(a, b [2]string) int { return cmp.Or(strings.Compare(a[0], b[0]), strings.Compare(a[1], b[1])) })
	var out []string
	for _, p := range pairs {
		out = append(out, p[0]+"="+p[1])
	}
	return strings.Join(out, "&")
}
