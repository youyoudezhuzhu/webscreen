package sagent

import "testing"

// The privileged (root secure capture) mode is opt-in. These tests pin the
// decision that makes the agent fall back to standard capture instead of
// failing the whole session.
func TestIsPrivilegedCaptureRequested(t *testing.T) {
	cases := []struct {
		name string
		cfg  map[string]string
		want bool
	}{
		{"nil config", nil, false},
		{"standard", map[string]string{"capture_mode": "standard"}, false},
		{"root", map[string]string{"capture_mode": "root"}, true},
		{"auto", map[string]string{"capture_mode": "auto"}, true},
		{"case/space insensitive", map[string]string{"capture_mode": "  ROOT "}, true},
		{"legacy secure_capture=true", map[string]string{"secure_capture": "true"}, true},
		{"legacy secure_capture=false", map[string]string{"secure_capture": "false"}, false},
		{"unset", map[string]string{}, false},
	}
	for _, c := range cases {
		if got := isPrivilegedCaptureRequested(c.cfg); got != c.want {
			t.Errorf("%s: isPrivilegedCaptureRequested(%v) = %v, want %v", c.name, c.cfg, got, c.want)
		}
	}
}
