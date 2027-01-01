package authentik_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"

	"github.com/pixil98/campaign-manager/internal/authentik"
)

const (
	testClientId = "test-client"
	testApiToken = "test-api-token"
)

// tokenEndpoint fakes authentik's token endpoint. It records each swap's
// form and hands out tokens that expire at once, so every call swaps again.
type tokenEndpoint struct {
	mu    sync.Mutex
	forms []url.Values
}

func (e *tokenEndpoint) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	e.mu.Lock()
	e.forms = append(e.forms, r.PostForm)
	e.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token": testApiToken, "token_type": "Bearer", "expires_in": 1,
	})
}

func TestNewServiceAccountClient(t *testing.T) {
	tokens := &tokenEndpoint{}
	tokenSrv := httptest.NewServer(tokens)
	t.Cleanup(tokenSrv.Close)

	var received []string
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received = append(received, r.Header.Get("Authorization"))
	}))
	t.Cleanup(apiSrv.Close)

	tokenFile := filepath.Join(t.TempDir(), "token")
	client := authentik.NewServiceAccountClient(t.Context(), tokenSrv.URL, testClientId, tokenFile)

	// The kubelet replaces the token between the two calls.
	for _, assertion := range []string{"test-assertion-1", "test-assertion-2"} {
		if err := os.WriteFile(tokenFile, []byte(assertion+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		resp, err := client.Get(apiSrv.URL)
		if err != nil {
			t.Fatalf("expected: no error; received: %v", err)
		}
		_ = resp.Body.Close()
	}

	expected := []url.Values{
		swapForm("test-assertion-1"),
		swapForm("test-assertion-2"),
	}
	if !reflect.DeepEqual(tokens.forms, expected) {
		t.Errorf("expected: %v; received: %v", expected, tokens.forms)
	}
	expectedHeaders := []string{"Bearer " + testApiToken, "Bearer " + testApiToken}
	if !reflect.DeepEqual(received, expectedHeaders) {
		t.Errorf("expected: %v; received: %v", expectedHeaders, received)
	}
}

func TestNewServiceAccountClientNeedsTheTokenFile(t *testing.T) {
	tokens := &tokenEndpoint{}
	tokenSrv := httptest.NewServer(tokens)
	t.Cleanup(tokenSrv.Close)

	missing := filepath.Join(t.TempDir(), "missing")
	client := authentik.NewServiceAccountClient(t.Context(), tokenSrv.URL, testClientId, missing)
	if _, err := client.Get(tokenSrv.URL); err == nil {
		t.Errorf("expected: an error; received: none")
	}
	if len(tokens.forms) != 0 {
		t.Errorf("expected: no swap; received: %v", tokens.forms)
	}
}

// swapForm is the form of a client credentials request for authentik's API,
// authenticated by assertion.
func swapForm(assertion string) url.Values {
	return url.Values{
		"grant_type":            {"client_credentials"},
		"client_id":             {testClientId},
		"client_assertion_type": {"urn:ietf:params:oauth:client-assertion-type:jwt-bearer"},
		"client_assertion":      {assertion},
		"scope":                 {"goauthentik.io/api"},
	}
}
