package webservice

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
)

func gatewayTestMaster(t *testing.T) *WebMaster {
	t.Helper()
	static := fstest.MapFS{
		"unlock.html":  &fstest.MapFile{Data: []byte("<html><head></head><body>unlock</body></html>")},
		"console.html": &fstest.MapFile{Data: []byte("<html><head></head><body>console</body></html>")},
		"screen.html":  &fstest.MapFile{Data: []byte("<html><head></head><body>screen</body></html>")},
		"static/x.js":  &fstest.MapFile{Data: []byte("//x")},
	}
	var fsys fs.FS = static
	wm := New(WebMasterConfig{}, fsys)
	wm.SetGateway("/app/webscreen", "/tmp/ignored.sock")
	wm.setRouter()
	return wm
}

// The fnOS unified gateway forwards /app/<appname>/... without stripping the
// prefix; the HTTP handler must strip it before gin routing, and tell HTML
// pages which <base> to use.
func TestGatewayPrefixStripping(t *testing.T) {
	wm := gatewayTestMaster(t)
	h := wm.prefixedHandler(true)

	// bare prefix -> redirect to the slash form
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "http://nas/app/webscreen", nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusTemporaryRedirect {
		t.Fatalf("bare prefix: status = %d, want 307", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "/app/webscreen/" {
		t.Fatalf("bare prefix: Location = %q", loc)
	}

	// healthz below the prefix -> routed like /healthz
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "http://nas/app/webscreen/healthz", nil)
	h.ServeHTTP(rec, req)
	// A not-yet-started service answers 503 on /healthz; what matters here is
	// that the route was reached below the prefix (i.e. not 404).
	if rec.Code != http.StatusOK && rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("prefixed /healthz: status = %d, body=%s", rec.Code, rec.Body.String())
	}
	if !contains(rec.Body.String(), "version") {
		t.Fatalf("prefixed /healthz did not reach the health handler: %s", rec.Body.String())
	}

	// HTML pages below the prefix get the deployment <base>
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "http://nas/app/webscreen/console", nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("prefixed console: status = %d", rec.Code)
	}
	if body := rec.Body.String(); !contains(body, `<base href="/app/webscreen/">`) || !contains(body, `window.__WS_BASE__="/app/webscreen/"`) {
		t.Fatalf("prefixed console missing base injection: %s", body)
	}

	// static assets are served after stripping too
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "http://nas/app/webscreen/static/x.js", nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("prefixed static: status = %d", rec.Code)
	}
}

// Direct LAN access (TCP listener) has no prefix and must keep working with
// base "/". It also must not trust the gateway-only header.
func TestDirectAccessKeepsRootBase(t *testing.T) {
	wm := gatewayTestMaster(t)
	h := wm.prefixedHandler(false)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "http://nas/console", nil)
	req.Header.Set("X-WS-Gateway", "1") // spoof attempt on the TCP listener
	req.Header.Set("X-Trim-Userid", "1000")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("direct console: status = %d", rec.Code)
	}
	if body := rec.Body.String(); !contains(body, `<base href="/">`) {
		t.Fatalf("direct console missing root base: %s", body)
	}
	if rec.Body.Len() == 0 {
		t.Fatal("empty body")
	}
}

func contains(haystack, needle string) bool {
	return len(haystack) >= len(needle) && (haystack == needle || indexOf(haystack, needle) >= 0)
}

func indexOf(haystack, needle string) int {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return i
		}
	}
	return -1
}

// Through the fnOS unified gateway the request arrives with Host=localhost and
// Origin=https://<id>.fnos.net, so the classic host match can never pass. The
// gateway marks the request with X-WS-Gateway + X-Trim-Userid, and the browser
// marks a same-origin handshake with Sec-Fetch-Site; that combination is the
// signal to trust.
func TestAllowedOriginGatewaySameOrigin(t *testing.T) {
	cases := []struct {
		name        string
		origin      string
		gateway     string
		trimUser    string
		secFetch    string
		wantAllowed bool
	}{
		{"gateway same-origin", "https://jiazhenhui.fnos.net", "1", "1000", "same-origin", true},
		{"gateway same-site", "https://jiazhenhui.fnos.net", "1", "1000", "same-site", true},
		{"gateway cross-site rejected", "https://evil.example", "1", "1000", "cross-site", false},
		{"gateway without fnOS user rejected", "https://jiazhenhui.fnos.net", "1", "", "same-origin", false},
		{"no gateway flag (spoofed header on TCP) rejected", "https://jiazhenhui.fnos.net", "", "1000", "same-origin", false},
		{"gateway https without fetch metadata", "https://jiazhenhui.fnos.net", "1", "1000", "", true},
	}
	for _, c := range cases {
		r := httptest.NewRequest(http.MethodGet, "http://localhost/screen/ws", nil)
		r.Host = "localhost"
		r.Header.Set("Origin", c.origin)
		if c.gateway != "" {
			r.Header.Set("X-WS-Gateway", c.gateway)
		}
		if c.trimUser != "" {
			r.Header.Set("X-Trim-Userid", c.trimUser)
		}
		if c.secFetch != "" {
			r.Header.Set("Sec-Fetch-Site", c.secFetch)
		}
		if got := allowedOrigin(r); got != c.wantAllowed {
			t.Errorf("%s: allowedOrigin = %v, want %v", c.name, got, c.wantAllowed)
		}
	}
}
