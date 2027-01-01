package command

import (
	"strings"
	"testing"
)

// lookupFrom works like os.LookupEnv over a fixed environment.
func lookupFrom(env map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		value, found := env[name]
		return value, found
	}
}

func requiredEnv() map[string]string {
	return map[string]string{
		envAuthentikURL:     "https://auth.example.com/",
		envOIDCIssuer:       "https://auth.example.com/application/o/test-app/",
		envOIDCClientId:     "test-client",
		envOIDCClientSecret: "test-secret",
		envPublicURL:        "https://campaigns.example.com",
	}
}

func TestConfigFromEnv(t *testing.T) {
	cases := map[string]struct {
		env      map[string]string
		expected config
	}{
		"uses the defaults for what isn't set": {
			env: requiredEnv(),
			expected: config{
				authentikURL:     "https://auth.example.com",
				tokenURL:         "https://auth.example.com/application/o/token/",
				apiClientId:      defaultAPIClientId,
				tokenFile:        defaultTokenFile,
				oidcIssuer:       "https://auth.example.com/application/o/test-app/",
				oidcClientId:     "test-client",
				oidcClientSecret: "test-secret",
				redirectURL:      "https://campaigns.example.com/callback",
				listenAddr:       defaultListenAddr,
			},
		},
		"uses what it's given": {
			env: func() map[string]string {
				env := requiredEnv()
				env[envAPIClientId] = "test-api-client"
				env[envTokenFile] = "/test/token"
				env[envListenAddr] = ":9080"
				env[envPublicURL] = "https://campaigns.example.com/"
				return env
			}(),
			expected: config{
				authentikURL:     "https://auth.example.com",
				tokenURL:         "https://auth.example.com/application/o/token/",
				apiClientId:      "test-api-client",
				tokenFile:        "/test/token",
				oidcIssuer:       "https://auth.example.com/application/o/test-app/",
				oidcClientId:     "test-client",
				oidcClientSecret: "test-secret",
				redirectURL:      "https://campaigns.example.com/callback",
				listenAddr:       ":9080",
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			received, err := configFromEnv(lookupFrom(tc.env))
			if err != nil {
				t.Fatalf("expected: no error; received: %v", err)
			}
			if received != tc.expected {
				t.Errorf("expected: %+v; received: %+v", tc.expected, received)
			}
		})
	}
}

func TestConfigFromEnvReportsEveryProblem(t *testing.T) {
	env := map[string]string{envAuthentikURL: "auth.example.com", envPublicURL: "/campaigns"}
	_, err := configFromEnv(lookupFrom(env))
	if err == nil {
		t.Fatalf("expected: an error; received: none")
	}
	for _, expected := range []string{
		envAuthentikURL + `: "auth.example.com" is not an absolute URL`,
		envPublicURL + `: "/campaigns" is not an absolute URL`,
		envOIDCIssuer + " is not set",
		envOIDCClientId + " is not set",
		envOIDCClientSecret + " is not set",
	} {
		if !strings.Contains(err.Error(), expected) {
			t.Errorf("expected: %q in the error; received: %v", expected, err)
		}
	}
}
