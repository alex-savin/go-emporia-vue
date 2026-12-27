package vue

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// hangingServer accepts requests and never finishes answering them. If
// sendHeaders is set, it hangs in the middle of the body.
func hangingServer(t *testing.T, sendHeaders bool) string {
	t.Helper()
	release := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sendHeaders {
			_, _ = w.Write([]byte(`{"devices":`))
			w.(http.Flusher).Flush()
		}
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() {
		close(release)
		ts.Close()
	})
	return ts.URL
}

func shorten(t *testing.T, timeout *time.Duration) {
	t.Helper()
	original := *timeout
	*timeout = 50 * time.Millisecond
	t.Cleanup(func() { *timeout = original })
}

// returnsWithin fails the test if f takes longer than limit.
func returnsWithin(t *testing.T, limit time.Duration, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f()
	}()
	select {
	case <-done:
	case <-time.After(limit):
		t.Fatalf("still running after %s", limit)
	}
}

func TestHangingRequestTimesOut(t *testing.T) {
	setupAuth(t)
	shorten(t, &requestTimeout)
	client, err := login("owner@example.com", "correct")
	if err != nil {
		t.Fatal(err)
	}
	for name, sendHeaders := range map[string]bool{"no response": false, "incomplete body": true} {
		t.Run(name, func(t *testing.T) {
			client.httpClient.SetBaseURL(hangingServer(t, sendHeaders))
			returnsWithin(t, 10*time.Second, func() {
				if devices := client.GetDevices(); devices != nil {
					t.Errorf("devices = %v, want nil", devices)
				}
			})
		})
	}
}

func TestHangingLoginTimesOut(t *testing.T) {
	setupAuth(t)
	client, err := login("owner@example.com", "correct")
	if err != nil {
		t.Fatal(err)
	}
	shorten(t, &authTimeout)
	t.Setenv("AWS_ENDPOINT_URL_COGNITO_IDENTITY_PROVIDER", hangingServer(t, false))
	returnsWithin(t, 10*time.Second, func() {
		if _, err := login("owner@example.com", "other password"); err == nil {
			t.Error("login: expected an error")
		}
	})
	client.credentials.token.Expiration = 1
	returnsWithin(t, 10*time.Second, func() {
		if err := client.ensureValidToken(); err == nil {
			t.Error("refresh: expected an error")
		}
	})
}
