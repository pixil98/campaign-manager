package web

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"

	"github.com/pixil98/campaign-manager/internal/campaign"
)

const (
	testClientId     = "test-client"
	testClientSecret = "test-secret"
	testCode         = "test-code"
	testKeyId        = "test-key"
)

// fakeProvider is an OpenID Connect provider that issues tokens which
// expire at once, so each identify refreshes.
type fakeProvider struct {
	srv *httptest.Server
	key *rsa.PrivateKey

	mu sync.Mutex
	// code is the login code's nonce and PKCE challenge.
	codeNonce, codeChallenge string
	// idNonce, when set, replaces the nonce in ID tokens.
	idNonce string
	// refreshRevoked makes refreshing fail, as it does once someone's banned.
	refreshRevoked bool
	// claims is what userinfo says.
	claims map[string]any
	issued int
	valid  map[string]bool
}

func newFakeProvider(t *testing.T) *fakeProvider {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := &fakeProvider{key: key, valid: make(map[string]bool), claims: map[string]any{
		"sub":                "test-sub",
		"preferred_username": "test-officer",
		"campaigns":          map[string]any{"foo": []string{"read", "write", "manage"}},
		"campaign_admin":     false,
	}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", p.discovery)
	mux.HandleFunc("GET /jwks", p.jwks)
	mux.HandleFunc("POST /token", p.token)
	mux.HandleFunc("GET /userinfo", p.userinfo)
	p.srv = httptest.NewServer(mux)
	t.Cleanup(p.srv.Close)
	return p
}

func (p *fakeProvider) discovery(w http.ResponseWriter, _ *http.Request) {
	u := p.srv.URL
	writeTestJSON(w, http.StatusOK, map[string]any{
		"issuer": u, "authorization_endpoint": u + "/authorize", "token_endpoint": u + "/token",
		"userinfo_endpoint": u + "/userinfo", "jwks_uri": u + "/jwks", "end_session_endpoint": u + "/end-session",
		"id_token_signing_alg_values_supported": []string{"RS256"},
	})
}

func (p *fakeProvider) jwks(w http.ResponseWriter, _ *http.Request) {
	writeTestJSON(w, http.StatusOK, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{
		{Key: &p.key.PublicKey, KeyID: testKeyId, Algorithm: string(jose.RS256), Use: "sig"},
	}})
}

func (p *fakeProvider) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		writeTestJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_request"})
		return
	}
	id, secret, ok := r.BasicAuth()
	if !ok {
		id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	if id != testClientId || secret != testClientSecret {
		writeTestJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_client"})
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	nonce := ""
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		if r.PostForm.Get("code") != testCode || base64.RawURLEncoding.EncodeToString(sum[:]) != p.codeChallenge {
			writeTestJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_grant"})
			return
		}
		nonce = p.codeNonce
		if p.idNonce != "" {
			nonce = p.idNonce
		}
	case "refresh_token":
		if p.refreshRevoked || r.PostForm.Get("refresh_token") != "test-refresh" {
			writeTestJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_grant"})
			return
		}
	default:
		writeTestJSON(w, http.StatusBadRequest, map[string]any{"error": "unsupported_grant_type"})
		return
	}
	p.issued++
	access := fmt.Sprintf("test-access-%d", p.issued)
	p.valid[access] = true
	writeTestJSON(w, http.StatusOK, map[string]any{
		"access_token": access, "token_type": "Bearer", "expires_in": 1,
		"refresh_token": "test-refresh", "id_token": p.idToken(nonce),
	})
}

func (p *fakeProvider) idToken(nonce string) string {
	now := time.Now()
	claims, _ := json.Marshal(map[string]any{
		"iss": p.srv.URL, "aud": testClientId, "sub": "test-sub", "nonce": nonce,
		"iat": now.Unix(), "exp": now.Add(time.Hour).Unix(),
	})
	key := jose.SigningKey{Algorithm: jose.RS256, Key: jose.JSONWebKey{Key: p.key, KeyID: testKeyId}}
	signer, err := jose.NewSigner(key, (&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		panic(err)
	}
	signed, err := signer.Sign(claims)
	if err != nil {
		panic(err)
	}
	raw, err := signed.CompactSerialize()
	if err != nil {
		panic(err)
	}
	return raw
}

func (p *fakeProvider) userinfo(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || !p.valid[token] {
		writeTestJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_token"})
		return
	}
	writeTestJSON(w, http.StatusOK, p.claims)
}

func writeTestJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func newTestLogin(t *testing.T, p *fakeProvider) *Login {
	t.Helper()
	l, err := NewLogin(t.Context(), p.srv.URL, testClientId, testClientSecret,
		"https://campaigns.example.com/callback", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("expected: no error; received: %v", err)
	}
	return l
}

// callback is what the browser sends back from the provider after begin.
type callback struct {
	query   url.Values
	cookies []*http.Cookie
}

// beginLogin starts a login, lets p accept it, and returns the callback.
func beginLogin(t *testing.T, p *fakeProvider, l *Login) callback {
	t.Helper()
	rec := httptest.NewRecorder()
	l.begin(rec, httptest.NewRequest(http.MethodGet, "/login", nil))
	to, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	q := to.Query()
	if q.Get("code_challenge_method") != "S256" || q.Get("client_id") != testClientId {
		t.Fatalf("expected: an S256 PKCE login for %s; received: %s", testClientId, to)
	}
	p.mu.Lock()
	p.codeNonce, p.codeChallenge = q.Get("nonce"), q.Get("code_challenge")
	p.mu.Unlock()
	return callback{
		query:   url.Values{"code": {testCode}, "state": {q.Get("state")}},
		cookies: rec.Result().Cookies(),
	}
}

// finishLogin sends cb to l and returns the session cookie it sets, if any.
func finishLogin(l *Login, cb callback) (*http.Cookie, error) {
	req := httptest.NewRequest(http.MethodGet, "/callback?"+cb.query.Encode(), nil)
	for _, c := range cb.cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	err := l.finish(rec, req)
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookie && c.Value != "" {
			return c, err
		}
	}
	return nil, err
}

func identifyWith(l *Login, session *http.Cookie) (person, error) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	if session != nil {
		req.AddCookie(session)
	}
	return l.identify(req)
}

func TestLoginLogsIn(t *testing.T) {
	p := newFakeProvider(t)
	l := newTestLogin(t, p)
	session, err := finishLogin(l, beginLogin(t, p, l))
	if err != nil {
		t.Fatalf("expected: no error; received: %v", err)
	}
	if session == nil || !session.Secure || !session.HttpOnly || session.SameSite != http.SameSiteLaxMode {
		t.Fatalf("expected: a secure, HTTP-only, lax session cookie; received: %+v", session)
	}
	received, err := identifyWith(l, session)
	if err != nil {
		t.Fatalf("expected: no error; received: %v", err)
	}
	expected := person{username: "test-officer", caller: campaign.Caller{
		Permissions: map[campaign.Id][]campaign.Permission{
			"foo": {campaign.PermissionRead, campaign.PermissionWrite, campaign.PermissionManage},
		},
	}}
	if !reflect.DeepEqual(received, expected) {
		t.Errorf("expected: %+v; received: %+v", expected, received)
	}
}

func TestLoginRefusesABadCallback(t *testing.T) {
	cases := map[string]func(p *fakeProvider, cb *callback){
		"a state that doesn't match": func(_ *fakeProvider, cb *callback) {
			cb.query.Set("state", "test-wrong-state")
		},
		"no login cookies": func(_ *fakeProvider, cb *callback) {
			cb.cookies = nil
		},
		"a PKCE verifier that doesn't match the challenge": func(_ *fakeProvider, cb *callback) {
			for _, c := range cb.cookies {
				if c.Name == verifierCookie {
					c.Value = "test-wrong-verifier"
				}
			}
		},
		"an ID token with another nonce": func(p *fakeProvider, _ *callback) {
			p.idNonce = "test-wrong-nonce"
		},
		"an error from the provider": func(_ *fakeProvider, cb *callback) {
			cb.query = url.Values{"error": {"access_denied"}, "state": cb.query["state"]}
		},
	}
	for name, spoil := range cases {
		t.Run(name, func(t *testing.T) {
			p := newFakeProvider(t)
			l := newTestLogin(t, p)
			cb := beginLogin(t, p, l)
			spoil(p, &cb)
			session, err := finishLogin(l, cb)
			if err == nil || session != nil {
				t.Errorf("expected: an error and no session; received: %v, %v", err, session)
			}
		})
	}
}

func TestLoginFollowsTheProvider(t *testing.T) {
	p := newFakeProvider(t)
	l := newTestLogin(t, p)
	session, err := finishLogin(l, beginLogin(t, p, l))
	if err != nil {
		t.Fatalf("expected: no error; received: %v", err)
	}

	// A change to someone's campaigns applies on their next request.
	p.mu.Lock()
	p.claims["campaigns"] = map[string]any{}
	p.claims["campaign_admin"] = true
	p.mu.Unlock()
	received, err := identifyWith(l, session)
	if err != nil {
		t.Fatalf("expected: no error; received: %v", err)
	}
	expected := campaign.Caller{Admin: true, Permissions: map[campaign.Id][]campaign.Permission{}}
	if !reflect.DeepEqual(received.caller, expected) {
		t.Errorf("expected: %+v; received: %+v", expected, received.caller)
	}

	// Once the provider won't refresh the token, the session ends, and
	// stays ended if the provider would again.
	for _, revoked := range []bool{true, false} {
		p.mu.Lock()
		p.refreshRevoked = revoked
		p.mu.Unlock()
		if _, err := identifyWith(l, session); !errors.Is(err, errLoggedOut) {
			t.Errorf("refresh revoked %t: expected: %v; received: %v", revoked, errLoggedOut, err)
		}
	}
}

func TestLoginMissingClaimsGrantNothing(t *testing.T) {
	p := newFakeProvider(t)
	l := newTestLogin(t, p)
	p.claims = map[string]any{"sub": "test-sub", "preferred_username": "test-nobody"}
	session, err := finishLogin(l, beginLogin(t, p, l))
	if err != nil {
		t.Fatalf("expected: no error; received: %v", err)
	}
	received, err := identifyWith(l, session)
	if err != nil {
		t.Fatalf("expected: no error; received: %v", err)
	}
	if received.caller.Admin || len(received.caller.Permissions) != 0 {
		t.Errorf("expected: no access; received: %+v", received.caller)
	}
}

func TestLoginEnd(t *testing.T) {
	p := newFakeProvider(t)
	l := newTestLogin(t, p)
	session, err := finishLogin(l, beginLogin(t, p, l))
	if err != nil {
		t.Fatalf("expected: no error; received: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/logout", nil)
	req.AddCookie(session)
	if received, expected := l.end(httptest.NewRecorder(), req), p.srv.URL+"/end-session"; received != expected {
		t.Errorf("expected: %q; received: %q", expected, received)
	}
	if _, err := identifyWith(l, session); !errors.Is(err, errLoggedOut) {
		t.Errorf("expected: %v; received: %v", errLoggedOut, err)
	}
}

func TestLoginWithNoSession(t *testing.T) {
	p := newFakeProvider(t)
	l := newTestLogin(t, p)
	cases := map[string]*http.Cookie{
		"no session cookie":  nil,
		"an unknown session": {Name: sessionCookie, Value: "test-unknown"},
	}
	for name, cookie := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := identifyWith(l, cookie); !errors.Is(err, errLoggedOut) {
				t.Errorf("expected: %v; received: %v", errLoggedOut, err)
			}
		})
	}
}
