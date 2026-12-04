package web

import (
	"bytes"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestConsoleServesTheEmbeddedModuleGraphWithoutCachedOldControls(t *testing.T) {
	mux := http.NewServeMux()
	consoleRoutes(mux)
	for _, path := range []string{"/", "/assets/console.mjs", "/assets/device-console.mjs", "/assets/device-model.mjs", "/assets/console.css"} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" || w.Body.Len() == 0 {
			t.Fatalf("console asset %s: status=%d headers=%v body=%s", path, w.Code, w.Header(), w.Body.String())
		}
		if strings.HasSuffix(path, ".mjs") && !strings.Contains(w.Header().Get("Content-Type"), "javascript") {
			t.Fatalf("module %s is not executable JavaScript: %s", path, w.Header().Get("Content-Type"))
		}
	}
	if !strings.Contains(string(index), `type="module" src="/assets/console.mjs"`) {
		t.Fatal("HTML does not load the declared console entry module")
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/assets/missing.mjs", nil))
	if w.Code != http.StatusNotFound {
		t.Fatal("missing module was replaced by the HTML shell")
	}
}

func TestSettingsRejectRebindingAndCrossOriginWrites(t *testing.T) {
	for _, tc := range []struct {
		host, origin string
		want         int
	}{
		{"127.0.0.1:18124", "http://127.0.0.1:18124", http.StatusOK},
		{"localhost:18124", "", http.StatusOK},
		{"192.0.2.10:18124", "http://192.0.2.10:18124", http.StatusOK},
		{"198.51.100.10:18124", "http://198.51.100.10:18124", http.StatusOK},
		{"homeassistant.local:18124", "http://homeassistant.local:18124", http.StatusOK},
		{"attacker.example:18124", "http://attacker.example:18124", http.StatusForbidden},
		{"127.0.0.1:18124", "http://attacker.example", http.StatusForbidden},
		{"192.0.2.10:18124", "http://attacker.example", http.StatusForbidden},
	} {
		r := httptest.NewRequest("POST", "http://"+tc.host+"/api/action", nil)
		r.Header.Set("Origin", tc.origin)
		w := httptest.NewRecorder()
		originGuard(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })).ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("host %s origin %s: got %d, want %d", tc.host, tc.origin, w.Code, tc.want)
		}
	}
}

func TestCallbackProxyPreservesOAuthAndRebuildsForwardingHeaders(t *testing.T) {
	requests := make(chan *http.Request, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r.Clone(r.Context())
		w.Write([]byte("callback received"))
	}))
	defer upstream.Close()
	target, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(previous)
	r := httptest.NewRequest("GET", "http://homeassistant.local:8123/api/webhook/test?code=test%2Bcredential&state=test-state", nil)
	r.RemoteAddr = "192.0.2.50:54321"
	r.Header.Set("X-Forwarded-For", "203.0.113.12")
	r.Header.Set("X-Forwarded-Host", "attacker.example")
	r.Header.Set("X-Forwarded-Proto", "https")
	r.Header.Set("Forwarded", "for=203.0.113.12;host=attacker.example")
	w := httptest.NewRecorder()
	callbackProxy(target).ServeHTTP(w, r)
	got := <-requests
	if w.Code != http.StatusOK || w.Body.String() != "callback received" {
		t.Fatalf("callback response: %d %s", w.Code, w.Body.String())
	}
	if got.URL.RequestURI() != r.URL.RequestURI() || got.Host != r.Host {
		t.Fatalf("OAuth URL changed: %s host %s", got.URL.RequestURI(), got.Host)
	}
	for name, want := range map[string]string{
		"X-Forwarded-For": "192.0.2.50", "X-Forwarded-Host": "homeassistant.local:8123",
		"X-Forwarded-Proto": "http", "Forwarded": "",
	} {
		if value := got.Header.Get(name); value != want {
			t.Errorf("%s: got %q, want %q", name, value, want)
		}
	}
	if strings.Contains(logs.String(), "credential") || strings.Contains(logs.String(), "test-state") || !strings.Contains(logs.String(), "status=200") {
		t.Fatalf("callback log must contain status without OAuth credentials: %s", logs.String())
	}
}
