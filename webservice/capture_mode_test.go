package webservice

import (
	"testing"

	"webscreen/sdriver/scrcpy"
)

// The UI decides between "standard / root / auto" from this mapping, so keep it
// explicit: privileged capture is possible exactly when uid 1000 is reachable.
func TestCaptureModeInfoMapping(t *testing.T) {
	ok := toCaptureModeInfo("SERIAL", scrcpy.CaptureProbe{
		RootAvailable:      true,
		SystemUIDAvailable: true,
		AndroidSDK:         36,
		SELinux:            "Permissive",
	})
	if !ok.SecureSupported || !ok.SystemUID || !ok.RootAvailable {
		t.Fatalf("uid1000 probe must be reported as supported: %+v", ok)
	}

	// root available but uid 1000 not reachable -> privileged capture NOT supported
	no := toCaptureModeInfo("SERIAL", scrcpy.CaptureProbe{
		RootAvailable:       true,
		SystemUIDAvailable:  false,
		SecureCaptureReason: "su ignores the requested uid",
	})
	if no.SecureSupported {
		t.Fatalf("uid1000 unavailable must not be reported as supported: %+v", no)
	}
	if no.Reason == "" {
		t.Fatalf("reason must be propagated")
	}
}

func TestCaptureModeRequiresDevice(t *testing.T) {
	wm := New(WebMasterConfig{}, nil)
	info := wm.ProbeCaptureMode("", true)
	if info.SecureSupported {
		t.Fatalf("empty device id must not be reported as supported: %+v", info)
	}
	if info.Reason == "" {
		t.Fatalf("missing reason for empty device id")
	}
}
