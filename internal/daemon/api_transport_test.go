package daemon

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestControlAPIRejectsRemotePlaintextOnEveryRoute(t *testing.T) {
	d := multiEngineTestDaemon(t)
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/v1/engines"},
		{http.MethodGet, "/v1/engines/foreground"},
		{http.MethodGet, "/v1/engines/foreground/metrics"},
		{http.MethodGet, "/v1/engines/foreground/logs"},
		{http.MethodPost, "/v1/start"},
		{http.MethodPost, "/v1/stop"},
		{http.MethodGet, "/v1/aliases/friendly"},
		{http.MethodPost, "/v1/aliases/friendly/start"},
	} {
		req := httptest.NewRequest(tc.method, "http://example.com"+tc.path, nil)
		req.RemoteAddr = "192.0.2.10:1234"
		req.Header.Set("Authorization", "Bearer sekrit")
		rec := httptest.NewRecorder()
		d.Handler("sekrit").ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "requires TLS") {
			t.Errorf("remote plaintext %s %s = %d %s, want sanitised TLS refusal", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}

func TestControlAPIPermitsAuthenticatedLoopbackAndTLS(t *testing.T) {
	d := multiEngineTestDaemon(t)
	for _, tc := range []struct {
		name       string
		target     string
		remoteAddr string
		tls        bool
		token      string
	}{
		{
			name:       "loopback reverse proxy HTTP",
			target:     "http://example.com/v1/engines",
			remoteAddr: "127.0.0.1:1234",
			token:      "sekrit",
		},
		{
			name:       "remote TLS",
			target:     "https://example.com/v1/engines",
			remoteAddr: "192.0.2.10:1234",
			tls:        true,
			token:      "sekrit",
		},
		{
			name:       "tokenless loopback",
			target:     "http://example.com/v1/engines",
			remoteAddr: "127.0.0.1:1234",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.target, nil)
			req.RemoteAddr = tc.remoteAddr
			if tc.tls {
				req.TLS = &tls.ConnectionState{}
			}
			if tc.token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.token)
			}
			rec := httptest.NewRecorder()
			d.Handler(tc.token).ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("request = %d %s, want 200", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestControlAPITransportUsesRemoteAddrNotForwardedFor(t *testing.T) {
	d := multiEngineTestDaemon(t)
	for _, tc := range []struct {
		name       string
		remoteAddr string
		forwarded  string
		want       int
	}{
		{name: "loopback proxy with forwarded remote client", remoteAddr: "127.0.0.1:1234", forwarded: "192.0.2.20", want: http.StatusOK},
		{name: "remote client cannot spoof loopback", remoteAddr: "192.0.2.10:1234", forwarded: "127.0.0.1", want: http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://example.com/v1/engines", nil)
			req.RemoteAddr = tc.remoteAddr
			req.Header.Set("X-Forwarded-For", tc.forwarded)
			req.Header.Set("Authorization", "Bearer sekrit")
			rec := httptest.NewRecorder()
			d.Handler("sekrit").ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("request = %d %s, want %d", rec.Code, rec.Body.String(), tc.want)
			}
		})
	}
}

func TestControlAPIRequiresTokenForRemoteRequestsOnEveryRoute(t *testing.T) {
	d := multiEngineTestDaemon(t)
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/v1/engines"},
		{http.MethodGet, "/v1/engines/foreground"},
		{http.MethodGet, "/v1/engines/foreground/metrics"},
		{http.MethodGet, "/v1/engines/foreground/logs"},
		{http.MethodPost, "/v1/start"},
		{http.MethodPost, "/v1/stop"},
		{http.MethodGet, "/v1/aliases/friendly"},
		{http.MethodPost, "/v1/aliases/friendly/start"},
	} {
		req := httptest.NewRequest(tc.method, "https://example.com"+tc.path, nil)
		req.RemoteAddr = "192.0.2.10:1234"
		req.TLS = &tls.ConnectionState{}
		rec := httptest.NewRecorder()
		d.Handler("").ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("remote tokenless %s %s = %d %s, want 401", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}
