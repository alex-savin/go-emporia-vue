package vue

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/cognitoidentityprovider/types"
	"gopkg.in/yaml.v3"
)

// fakeCognito answers InitiateAuth and counts the calls per flow.
type fakeCognito struct {
	mu           sync.Mutex
	password     string
	refreshToken string // the refresh token that is accepted
	logins       int
	refreshes    int
}

func (f *fakeCognito) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AuthFlow       string
		AuthParameters map[string]string
	}
	_ = json.NewDecoder(r.Body).Decode(&req)

	f.mu.Lock()
	defer f.mu.Unlock()
	ok := false
	switch req.AuthFlow {
	case "USER_PASSWORD_AUTH":
		f.logins++
		ok = req.AuthParameters["PASSWORD"] == f.password
	default:
		f.refreshes++
		ok = req.AuthParameters["REFRESH_TOKEN"] == f.refreshToken
	}

	w.Header().Set("Content-Type", "application/x-amz-json-1.1")
	if !ok {
		w.Header().Set("X-Amzn-ErrorType", "NotAuthorizedException")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"__type":"NotAuthorizedException","message":"Incorrect username or password."}`))
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"AuthenticationResult": map[string]any{
		"AccessToken": "access", "IdToken": "id", "RefreshToken": f.refreshToken, "ExpiresIn": 3600,
	}})
}

func (f *fakeCognito) counts() (logins, refreshes int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.logins, f.refreshes
}

// setupAuth points the client at a fake Cognito, a fake Emporia API and an empty
// token cache. It returns the fake Cognito and the cache's path.
func setupAuth(t *testing.T) (fake *fakeCognito, cachePath string) {
	t.Helper()
	fake = &fakeCognito{password: "correct", refreshToken: "refresh"}
	cognitoServer := httptest.NewServer(fake)
	t.Cleanup(cognitoServer.Close)
	t.Setenv("AWS_ENDPOINT_URL_COGNITO_IDENTITY_PROVIDER", cognitoServer.URL)

	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"devices":[]}`))
	}))
	t.Cleanup(api.Close)
	root := apiURLs["API_ROOT"]
	apiURLs["API_ROOT"] = api.URL
	t.Cleanup(func() { apiURLs["API_ROOT"] = root })

	cachePath = filepath.Join(t.TempDir(), "credentials.yaml")
	t.Setenv("EMPORIA_CREDENTIALS_FILE", cachePath)
	return fake, cachePath
}

func login(username, password string) (*Client, error) {
	return NewClient(quietLogger(), &Config{Emporia: Emporia{
		Credentials: Credentials{Username: username, Password: password},
		Cognito:     Cognito{ClientID: "client", Region: "us-east-2"},
	}})
}

func editToken(t *testing.T, path string, edit func(*token)) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var tok token
	if err := yaml.Unmarshal(data, &tok); err != nil {
		t.Fatal(err)
	}
	edit(&tok)
	if data, err = yaml.Marshal(&tok); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCachedTokenIsReusedForSameCredentials(t *testing.T) {
	fake, _ := setupAuth(t)
	for i := 0; i < 2; i++ {
		if _, err := login("owner@example.com", "correct"); err != nil {
			t.Fatal(err)
		}
	}
	if logins, _ := fake.counts(); logins != 1 {
		t.Errorf("logins = %d, want 1 (the second client should use the cache)", logins)
	}
}

func TestCachedTokenDoesNotAcceptWrongPassword(t *testing.T) {
	_, path := setupAuth(t)
	if _, err := login("owner@example.com", "correct"); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(path)

	_, err := login("owner@example.com", "wrong")
	var notAuthorized *types.NotAuthorizedException
	if !errors.As(err, &notAuthorized) {
		t.Errorf("wrong password: err = %v, want NotAuthorizedException", err)
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(after, before) {
		t.Error("a rejected login must not change the token cache")
	}
}

func TestCachedTokenIsNotUsedForAnotherAccount(t *testing.T) {
	fake, _ := setupAuth(t)
	for _, user := range []string{"owner@example.com", "other@example.com"} {
		if _, err := login(user, "correct"); err != nil {
			t.Fatal(err)
		}
	}
	if logins, _ := fake.counts(); logins != 2 {
		t.Errorf("logins = %d, want 2", logins)
	}
}

func TestLegacyTokenCacheRequiresLogin(t *testing.T) {
	_, path := setupAuth(t)
	if _, err := login("owner@example.com", "correct"); err != nil {
		t.Fatal(err)
	}
	editToken(t, path, func(tok *token) { tok.Username, tok.PasswordHash = "", "" })
	if _, err := login("owner@example.com", "wrong"); err == nil {
		t.Error("a cache without recorded credentials must not accept a wrong password")
	}
	if _, err := login("owner@example.com", "correct"); err != nil {
		t.Errorf("correct password: %v", err)
	}
}

func TestExpiredTokenIsRefreshed(t *testing.T) {
	fake, path := setupAuth(t)
	if _, err := login("owner@example.com", "correct"); err != nil {
		t.Fatal(err)
	}
	editToken(t, path, func(tok *token) { tok.Expiration = 1 })
	if _, err := login("owner@example.com", "correct"); err != nil {
		t.Fatal(err)
	}
	if logins, refreshes := fake.counts(); logins != 1 || refreshes != 1 {
		t.Errorf("logins, refreshes = %d, %d; want 1, 1", logins, refreshes)
	}
}

func TestExpiredRefreshTokenFallsBackToPassword(t *testing.T) {
	fake, _ := setupAuth(t)
	c, err := login("owner@example.com", "correct")
	if err != nil {
		t.Fatal(err)
	}
	c.credentials.token.Expiration = time.Now().Add(-time.Minute).Unix()
	c.credentials.token.Refresh = "revoked"
	if err := c.ensureValidToken(); err != nil {
		t.Fatalf("ensureValidToken: %v", err)
	}
	if logins, _ := fake.counts(); logins != 2 {
		t.Errorf("logins = %d, want 2", logins)
	}
}

func TestRejectedPasswordIsNotRetried(t *testing.T) {
	fake, _ := setupAuth(t)
	c, err := login("owner@example.com", "correct")
	if err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	fake.password = "changed"
	fake.mu.Unlock()
	c.credentials.token.Expiration = 1
	c.credentials.token.Refresh = "revoked"
	for i := 0; i < 3; i++ {
		if err := c.ensureValidToken(); err == nil {
			t.Fatal("expected an error")
		}
	}
	if logins, _ := fake.counts(); logins != 2 {
		t.Errorf("logins = %d, want 2 (the rejected password is tried once)", logins)
	}
}
