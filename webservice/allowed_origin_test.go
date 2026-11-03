package webservice

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

// These tests pin the Origin policy that 1.4.0 initially got wrong: the strict
// "Origin must equal Host" check broke every access path that goes through a
// same-machine reverse proxy (fnOS remote access, cloudflared, nginx), because
// those relays rewrite the Host header. The symptom was a 403 on /screen/ws and
// a permanently reconnecting workbench with no video.

func originReq(t *testing.T, host, origin, remoteAddr string) *http.Request {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "http://"+host+"/screen/ws", nil)
	req.Host = host
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if remoteAddr != "" {
		req.RemoteAddr = remoteAddr
	}
	return req
}

func firstNonLoopbackIP(t *testing.T) string {
	t.Helper()
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Skipf("cannot list interface addresses: %v", err)
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && !n.IP.IsLoopback() && n.IP.To4() != nil {
			return n.IP.String()
		}
	}
	t.Skip("no non-loopback IPv4 address on this host")
	return ""
}

func TestAllowedOriginSameHostDifferentPort(t *testing.T) {
	t.Setenv("webscreen_allow_any_origin", "")
	t.Setenv("webscreen_allowed_origins", "")
	t.Setenv("webscreen_strict_origin", "")

	// Reverse proxy terminating on another port (443/8080 -> 8079).
	if !allowedOrigin(originReq(t, "nas.local:8079", "https://nas.local", "192.0.2.10:5000")) {
		t.Error("same host on a different port must be allowed")
	}
}

func TestAllowedOriginSameMachineProxy(t *testing.T) {
	t.Setenv("webscreen_allow_any_origin", "")
	t.Setenv("webscreen_allowed_origins", "")
	t.Setenv("webscreen_strict_origin", "")

	// fnOS remote access / cloudflared: Origin is the public domain, the relay
	// rewrote Host to the upstream address, and the peer is this machine.
	if !allowedOrigin(originReq(t, "127.0.0.1:8079", "https://webscreen.example.fnos.net", "127.0.0.1:52344")) {
		t.Error("same-machine reverse proxy (loopback peer) must be allowed")
	}

	lanIP := firstNonLoopbackIP(t)
	if !allowedOrigin(originReq(t, lanIP+":8079", "https://webscreen.example.fnos.net", lanIP+":52344")) {
		t.Errorf("same-machine reverse proxy over the LAN address (%s) must be allowed", lanIP)
	}
}

func TestAllowedOriginRejectsCrossSiteFromOtherHost(t *testing.T) {
	t.Setenv("webscreen_allow_any_origin", "")
	t.Setenv("webscreen_allowed_origins", "")
	t.Setenv("webscreen_strict_origin", "")

	lanIP := firstNonLoopbackIP(t)
	// A browser on another machine: peer is neither loopback nor a local
	// address, so it cannot be a same-machine proxy.
	if allowedOrigin(originReq(t, lanIP+":8079", "http://evil.example.com", "192.0.2.99:41000")) {
		t.Error("cross-site upgrade from another host must be rejected")
	}
}

func TestAllowedOriginAllowlistAndStrict(t *testing.T) {
	t.Setenv("webscreen_allow_any_origin", "")
	t.Setenv("webscreen_strict_origin", "")

	t.Setenv("webscreen_allowed_origins", "")
	if allowedOrigin(originReq(t, "127.0.0.1:8079", "https://configured.example", "192.0.2.99:41000")) {
		t.Error("unlisted origin from a remote peer must be rejected by default")
	}

	t.Setenv("webscreen_allowed_origins", "https://configured.example")
	if !allowedOrigin(originReq(t, "127.0.0.1:8079", "https://configured.example", "192.0.2.99:41000")) {
		t.Error("webscreen_allowed_origins must allow the listed origin")
	}

	// Strict mode disables the same-machine proxy allowance: operators behind a
	// proxy should then list the public origin explicitly.
	t.Setenv("webscreen_allowed_origins", "")
	t.Setenv("webscreen_strict_origin", "1")
	if allowedOrigin(originReq(t, "127.0.0.1:8079", "https://webscreen.example.fnos.net", "127.0.0.1:52344")) {
		t.Error("webscreen_strict_origin=1 must reject a mismatching Origin even from a local proxy")
	}
}
