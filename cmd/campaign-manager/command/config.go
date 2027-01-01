package command

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// The environment variables campaign-manager reads.
const (
	// authentik's address, for its API and its token endpoint. Required.
	envAuthentikURL = "AUTHENTIK_URL"
	// The OAuth client campaign-manager swaps its service account token
	// through, for authentik's API.
	envAPIClientId = "AUTHENTIK_API_CLIENT_ID"
	// Where the kubelet keeps campaign-manager's service account token,
	// minted for authentik.
	envTokenFile = "SERVICE_ACCOUNT_TOKEN_FILE"
	// The OpenID Connect issuer people log in through. Required.
	envOIDCIssuer = "OIDC_ISSUER"
	// The website's OAuth client. Both required.
	envOIDCClientId     = "OIDC_CLIENT_ID"
	envOIDCClientSecret = "OIDC_CLIENT_SECRET"
	// The website's address as people reach it, such as
	// https://campaigns.example.com. Required.
	envPublicURL = "PUBLIC_URL"
	// Where the website listens.
	envListenAddr = "LISTEN_ADDR"
)

const (
	defaultAPIClientId = "campaign-manager-api"
	defaultTokenFile   = "/var/run/secrets/authentik/token"
	defaultListenAddr  = ":8080"

	// tokenPath is authentik's token endpoint, under its address.
	tokenPath = "/application/o/token/"
	// callbackPath is where the login provider sends people back to.
	callbackPath = "/callback"
)

// config is campaign-manager's settings.
type config struct {
	authentikURL     string
	tokenURL         string
	apiClientId      string
	tokenFile        string
	oidcIssuer       string
	oidcClientId     string
	oidcClientSecret string
	redirectURL      string
	listenAddr       string
}

// configFromEnv reads the settings with lookup, which works like
// os.LookupEnv, and reports every problem at once.
func configFromEnv(lookup func(string) (string, bool)) (config, error) {
	var errs []error
	required := func(name string) string {
		value, _ := lookup(name)
		if value == "" {
			errs = append(errs, fmt.Errorf("%s is not set", name))
		}
		return value
	}
	optional := func(name, fallback string) string {
		if value, found := lookup(name); found && value != "" {
			return value
		}
		return fallback
	}
	// absolute reads the URL in name, without a trailing slash.
	absolute := func(name string) string {
		value := required(name)
		if value == "" {
			return ""
		}
		u, err := url.Parse(value)
		if err != nil || !u.IsAbs() || u.Host == "" {
			errs = append(errs, fmt.Errorf("%s: %q is not an absolute URL", name, value))
			return ""
		}
		return strings.TrimSuffix(value, "/")
	}

	authentikURL := absolute(envAuthentikURL)
	publicURL := absolute(envPublicURL)
	cfg := config{
		authentikURL:     authentikURL,
		tokenURL:         authentikURL + tokenPath,
		apiClientId:      optional(envAPIClientId, defaultAPIClientId),
		tokenFile:        optional(envTokenFile, defaultTokenFile),
		oidcIssuer:       required(envOIDCIssuer),
		oidcClientId:     required(envOIDCClientId),
		oidcClientSecret: required(envOIDCClientSecret),
		redirectURL:      publicURL + callbackPath,
		listenAddr:       optional(envListenAddr, defaultListenAddr),
	}
	if err := errors.Join(errs...); err != nil {
		return config{}, err
	}
	return cfg, nil
}
