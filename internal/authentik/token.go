package authentik

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"
)

const (
	// apiScope lets a token call authentik's API.
	apiScope = "goauthentik.io/api"
	// jwtBearer says the client assertion is a JWT (RFC 7523).
	jwtBearer = "urn:ietf:params:oauth:client-assertion-type:jwt-bearer"
)

// NewServiceAccountClient returns an HTTP client that calls authentik's API
// as campaign-manager. When it needs a token, it swaps the Kubernetes service
// account token in tokenFile for one from authentik's token endpoint at
// tokenURL, as OAuth client clientID. The file is read for each swap, since
// the kubelet replaces the token before it expires.
//
// oauth2's token sources take no context, so ctx is used for every swap. It
// should last as long as the client.
func NewServiceAccountClient(ctx context.Context, tokenURL, clientID, tokenFile string) *http.Client {
	src := &assertionSource{ctx: ctx, tokenURL: tokenURL, clientID: clientID, tokenFile: tokenFile}
	return oauth2.NewClient(ctx, oauth2.ReuseTokenSource(nil, src))
}

// assertionSource gets a token for authentik's API with client credentials,
// authenticated by a JWT client assertion instead of a secret.
type assertionSource struct {
	ctx       context.Context
	tokenURL  string
	clientID  string
	tokenFile string
}

func (s *assertionSource) Token() (*oauth2.Token, error) {
	assertion, err := os.ReadFile(s.tokenFile)
	if err != nil {
		return nil, fmt.Errorf("reading the service account token: %w", err)
	}
	cfg := clientcredentials.Config{
		ClientID: s.clientID,
		TokenURL: s.tokenURL,
		Scopes:   []string{apiScope},
		EndpointParams: url.Values{
			"client_assertion_type": {jwtBearer},
			"client_assertion":      {strings.TrimSpace(string(assertion))},
		},
		// With no secret, this sends only the client ID, in the form.
		AuthStyle: oauth2.AuthStyleInParams,
	}
	token, err := cfg.Token(s.ctx)
	if err != nil {
		return nil, fmt.Errorf("swapping the service account token: %w", err)
	}
	return token, nil
}
