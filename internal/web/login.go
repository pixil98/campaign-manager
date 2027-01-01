package web

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/pixil98/campaign-manager/internal/campaign"
)

const (
	// scopeCampaigns gets the campaigns and campaign_admin claims, from
	// authentik's campaigns scope mapping.
	scopeCampaigns = "campaigns"

	sessionCookie  = "__Host-session"
	stateCookie    = "__Host-login-state"
	nonceCookie    = "__Host-login-nonce"
	verifierCookie = "__Host-login-verifier"

	// loginTimeout is how long someone has to log in at the provider.
	loginTimeout = 10 * time.Minute
	// sessionIdle is how long a session lasts unused.
	sessionIdle = 12 * time.Hour
)

// errLoggedOut means a request isn't from anyone logged in.
var errLoggedOut = errors.New("not logged in")

// Login logs people in through an OpenID Connect provider, with the
// authorization code flow and PKCE. It keeps sessions in memory, so
// restarting campaign-manager logs everyone out. It asks the provider's
// userinfo endpoint who each request is from, so a change to someone's
// campaigns applies on their next request.
type Login struct {
	oauth    oauth2.Config
	provider *oidc.Provider
	verifier *oidc.IDTokenVerifier
	// endSession is the provider's logout page, if it has one.
	endSession string
	sessions   sessions
	logger     *slog.Logger
}

// NewLogin discovers the provider at issuer and returns a Login for OAuth
// client clientID. redirectURL is where the provider sends people back to:
// the site's address followed by /callback. ctx is used to fetch the
// provider's keys for as long as the Login is in use.
func NewLogin(
	ctx context.Context, issuer, clientID, clientSecret, redirectURL string, logger *slog.Logger,
) (*Login, error) {
	if logger == nil {
		return nil, errors.New("a logger is required")
	}
	provider, err := oidc.NewProvider(ctx, issuer)
	if err != nil {
		return nil, fmt.Errorf("discovering the login provider: %w", err)
	}
	var discovery struct {
		EndSession string `json:"end_session_endpoint"`
	}
	if err := provider.Claims(&discovery); err != nil {
		return nil, fmt.Errorf("reading the login provider's discovery document: %w", err)
	}
	return &Login{
		oauth: oauth2.Config{
			ClientID:     clientID,
			ClientSecret: clientSecret,
			Endpoint:     provider.Endpoint(),
			RedirectURL:  redirectURL,
			Scopes:       []string{oidc.ScopeOpenID, oidc.ScopeProfile, oidc.ScopeOfflineAccess, scopeCampaigns},
		},
		provider:   provider,
		verifier:   provider.VerifierContext(ctx, &oidc.Config{ClientID: clientID}),
		endSession: discovery.EndSession,
		logger:     logger,
	}, nil
}

// begin sends the browser to the provider to log in.
func (l *Login) begin(w http.ResponseWriter, r *http.Request) {
	state, nonce, verifier := rand.Text(), rand.Text(), oauth2.GenerateVerifier()
	setCookie(w, stateCookie, state, loginTimeout)
	setCookie(w, nonceCookie, nonce, loginTimeout)
	setCookie(w, verifierCookie, verifier, loginTimeout)
	url := l.oauth.AuthCodeURL(state, oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier))
	http.Redirect(w, r, url, http.StatusFound)
}

// finish checks the provider's answer to begin and starts a session.
func (l *Login) finish(w http.ResponseWriter, r *http.Request) error {
	query := r.URL.Query()
	if e := query.Get("error"); e != "" {
		return fmt.Errorf("the login provider said %q", e)
	}
	state, err := r.Cookie(stateCookie)
	if err != nil || query.Get("state") != state.Value {
		return errors.New("the login's state doesn't match")
	}
	nonce, err := r.Cookie(nonceCookie)
	if err != nil {
		return errors.New("the login's nonce is missing")
	}
	verifier, err := r.Cookie(verifierCookie)
	if err != nil {
		return errors.New("the login's PKCE verifier is missing")
	}
	for _, name := range []string{stateCookie, nonceCookie, verifierCookie} {
		setCookie(w, name, "", -1)
	}

	token, err := l.oauth.Exchange(r.Context(), query.Get("code"), oauth2.VerifierOption(verifier.Value))
	if err != nil {
		return fmt.Errorf("exchanging the login code: %w", err)
	}
	// The ID token comes as an extra field of the token response.
	raw, ok := token.Extra("id_token").(string)
	if !ok {
		return errors.New("the login provider sent no ID token")
	}
	idToken, err := l.verifier.Verify(r.Context(), raw)
	if err != nil {
		return fmt.Errorf("checking the ID token: %w", err)
	}
	if idToken.Nonce != nonce.Value {
		return errors.New("the ID token's nonce doesn't match")
	}
	setCookie(w, sessionCookie, l.sessions.add(token), 0)
	return nil
}

// end ends the request's session, if any, and returns where to send the
// browser to be logged out of the provider too.
func (l *Login) end(w http.ResponseWriter, r *http.Request) string {
	if c, err := r.Cookie(sessionCookie); err == nil {
		l.sessions.remove(c.Value)
	}
	setCookie(w, sessionCookie, "", -1)
	if l.endSession != "" {
		return l.endSession
	}
	return "/"
}

// identify returns who r is from, or an error wrapping errLoggedOut. If the
// provider won't say, it ends the session.
func (l *Login) identify(r *http.Request) (person, error) {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return person{}, errLoggedOut
	}
	s, ok := l.sessions.get(c.Value)
	if !ok {
		return person{}, errLoggedOut
	}
	p, err := l.person(r.Context(), s)
	if err != nil {
		l.sessions.remove(c.Value)
		l.logger.InfoContext(r.Context(), "ending a session", "error", err)
		return person{}, fmt.Errorf("%w: %w", errLoggedOut, err)
	}
	return p, nil
}

// person asks the provider who s's person is, refreshing s's token first if
// it has expired.
func (l *Login) person(ctx context.Context, s *session) (person, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	token, err := l.oauth.TokenSource(ctx, s.token).Token()
	if err != nil {
		return person{}, fmt.Errorf("refreshing the token: %w", err)
	}
	s.token = token
	info, err := l.provider.UserInfo(ctx, oauth2.StaticTokenSource(token))
	if err != nil {
		return person{}, fmt.Errorf("asking who's logged in: %w", err)
	}
	var c claims
	if err := info.Claims(&c); err != nil {
		return person{}, fmt.Errorf("reading the userinfo claims: %w", err)
	}
	return c.person(), nil
}

// setCookie sets a cookie only this site's pages get, over HTTPS. A maxAge
// of 0 makes it last until the browser closes, and -1 deletes it.
func setCookie(w http.ResponseWriter, name, value string, maxAge time.Duration) {
	c := &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/",
		Secure:   true,
		HttpOnly: true,
		// Lax, so the provider's redirect back carries the login cookies.
		SameSite: http.SameSiteLaxMode,
	}
	switch {
	case maxAge < 0:
		c.MaxAge = -1
	case maxAge > 0:
		c.MaxAge = int(maxAge / time.Second)
	}
	http.SetCookie(w, c)
}

// claims are what the userinfo endpoint says about someone. authentik's
// campaigns scope mapping adds Campaigns and CampaignAdmin; a missing claim
// grants nothing.
type claims struct {
	Username      string                                `json:"preferred_username"`
	Campaigns     map[campaign.Id][]campaign.Permission `json:"campaigns"`
	CampaignAdmin bool                                  `json:"campaign_admin"`
}

func (c claims) person() person {
	return person{
		username: c.Username,
		caller:   campaign.Caller{Admin: c.CampaignAdmin, Permissions: c.Campaigns},
	}
}

// person is who a request is from.
type person struct {
	username string
	caller   campaign.Caller
}

// sessions are the people logged in, by session Id. The zero value has none.
type sessions struct {
	mu   sync.Mutex
	byId map[string]*session
}

type session struct {
	// mu is held while the token is refreshed and used.
	mu    sync.Mutex
	token *oauth2.Token
	// lastUsed is guarded by sessions.mu.
	lastUsed time.Time
}

// add starts a session holding token and returns its Id. It also forgets
// sessions that have gone unused too long.
func (s *sessions) add(token *oauth2.Token) string {
	id := rand.Text()
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.byId == nil {
		s.byId = make(map[string]*session)
	}
	maps.DeleteFunc(s.byId, func(_ string, v *session) bool { return now.Sub(v.lastUsed) > sessionIdle })
	s.byId[id] = &session{token: token, lastUsed: now}
	return id
}

// get returns session id, if it exists and hasn't gone unused too long.
func (s *sessions) get(id string) (*session, bool) {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.byId[id]
	if !ok || now.Sub(v.lastUsed) > sessionIdle {
		delete(s.byId, id)
		return nil, false
	}
	v.lastUsed = now
	return v, true
}

func (s *sessions) remove(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.byId, id)
}
