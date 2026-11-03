package webservice

import (
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	sagent "webscreen/streamAgent"
)

// wsMediaRequested decides whether a browser session is served over the
// WebSocket transport. Both the URL parameter (used by the built-in UI) and the
// legacy driver-config flag must enable it.
func TestWSMediaRequested(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cases := []struct {
		name   string
		url    string
		config sagent.AgentConfig
		want   bool
	}{
		{"default webrtc", "/screen/ws", sagent.AgentConfig{}, false},
		{"query transport=ws", "/screen/ws?transport=ws", sagent.AgentConfig{}, true},
		{"legacy config flag", "/screen/ws", sagent.AgentConfig{DriverConfig: map[string]string{"websocket_instead_of_webrtc": "true"}}, true},
		{"config flag false", "/screen/ws", sagent.AgentConfig{DriverConfig: map[string]string{"websocket_instead_of_webrtc": "false"}}, false},
	}
	for _, c := range cases {
		w := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(w)
		ctx.Request = httptest.NewRequest("GET", c.url, nil)
		if got := wsMediaRequested(c.config, ctx); got != c.want {
			t.Errorf("%s: wsMediaRequested = %v, want %v", c.name, got, c.want)
		}
	}
}

// Removing an unknown subscriber must be a no-op (a browser may disconnect
// before the broadcaster is registered).
func TestWSManagerRemoveUnknownSubscriber(t *testing.T) {
	m := NewWebSocketManager()
	m.RemoveSubscriber("missing_device", 1)
	m.RemoveSubscriber("missing_device", 2)
}
