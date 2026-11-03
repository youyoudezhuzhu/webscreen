package webservice

import (
	"os"
	"path/filepath"
	"testing"
)

func TestIsSixDigits(t *testing.T) {
	cases := map[string]bool{
		"123456": true,
		"000000": true,
		"12345":  false,
		"1234567": false,
		"12345a": false,
		"":       false,
		" 12345": false,
		"12 456": false,
	}
	for in, want := range cases {
		if got := isSixDigits(in); got != want {
			t.Errorf("isSixDigits(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestDataDirPath(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("webscreen_datadir", tmp)
	if got := DataDirPath(); got != tmp {
		t.Fatalf("DataDirPath() = %q, want webscreen_datadir %q", got, tmp)
	}
	if want := filepath.Join(tmp, "pin.txt"); PINFile() != want {
		t.Fatalf("PINFile() = %q, want %q", PINFile(), want)
	}

	// The HOME fallback is what the Android app and manual runs use.
	home := t.TempDir()
	t.Setenv("webscreen_datadir", "")
	t.Setenv("HOME", home)
	if got := DataDirPath(); got != home {
		t.Fatalf("DataDirPath() HOME fallback = %q, want %q", got, home)
	}
}

func TestPINPersistence(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("webscreen_datadir", dir)

	pin, generated := LoadOrCreatePIN()
	if !generated {
		t.Fatal("first LoadOrCreatePIN must generate a PIN")
	}
	if !isSixDigits(pin) {
		t.Fatalf("generated PIN %q is not six digits", pin)
	}
	raw, err := os.ReadFile(PINFile())
	if err != nil {
		t.Fatalf("generated PIN was not persisted: %v", err)
	}
	if got := string(raw); got != pin {
		t.Fatalf("persisted PIN = %q, want %q", got, pin)
	}

	again, generated := LoadOrCreatePIN()
	if generated {
		t.Fatal("second LoadOrCreatePIN must reuse the persisted PIN")
	}
	if again != pin {
		t.Fatalf("second LoadOrCreatePIN = %q, want %q", again, pin)
	}

	if err := SavePIN("654321"); err != nil {
		t.Fatalf("SavePIN: %v", err)
	}
	if got, _ := LoadOrCreatePIN(); got != "654321" {
		t.Fatalf("LoadOrCreatePIN after SavePIN = %q, want 654321", got)
	}

	for _, bad := range []string{"12345", "1234567", "abcdef", ""} {
		if bad == "" {
			continue // empty means "remove", tested below
		}
		if err := SavePIN(bad); err == nil {
			t.Errorf("SavePIN(%q) must fail", bad)
		}
	}

	if err := SavePIN(""); err != nil {
		t.Fatalf("SavePIN(empty) must remove the PIN file: %v", err)
	}
	if _, err := os.Stat(PINFile()); !os.IsNotExist(err) {
		t.Fatalf("PIN file still exists after SavePIN(empty): %v", err)
	}
	// No PIN file -> a fresh PIN is generated (this is the "no -no-auth and no
	// -pin" path in main.go).
	if fresh, generated := LoadOrCreatePIN(); !generated || !isSixDigits(fresh) {
		t.Fatalf("LoadOrCreatePIN after removal = %q generated=%v", fresh, generated)
	}
}

func TestJWTPersistence(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("webscreen_datadir", dir)

	first := loadOrCreateJWTSecret()
	if len(first) < 32 {
		t.Fatalf("JWT secret is %d bytes, want >= 32", len(first))
	}
	raw, err := os.ReadFile(filepath.Join(dir, "jwt.key"))
	if err != nil {
		t.Fatalf("JWT secret was not persisted: %v", err)
	}
	if string(raw) != string(first) {
		t.Fatal("persisted JWT secret differs from the returned one")
	}

	// Restarting the process must not invalidate existing session tokens.
	second := loadOrCreateJWTSecret()
	if string(second) != string(first) {
		t.Fatal("JWT secret must be stable across restarts (otherwise everyone is logged out)")
	}
}

func TestStorageHealth(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("webscreen_datadir", dir)
	h := newHealthRegistry()
	h.setState(StateRunning, "ready")
	setStorageHealth(h)
	if got := h.ComponentStateOf(CompStorage); got != CompOK {
		t.Fatalf("storage health = %q, want OK", got)
	}
	if _, err := os.Stat(filepath.Join(dir, ".webscreen-write-test")); !os.IsNotExist(err) {
		t.Fatalf("write probe file was left behind: %v", err)
	}

	// A data dir that cannot be created must surface as a FAILED component and
	// a recorded error (on fnOS a wrong DATA_LIBRARY_PATH silently lost state).
	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatalf("create blocker file: %v", err)
	}
	t.Setenv("webscreen_datadir", filepath.Join(blocker, "sub"))
	h2 := newHealthRegistry()
	setStorageHealth(h2)
	if got := h2.ComponentStateOf(CompStorage); got != CompFailed {
		t.Fatalf("unwritable data dir: storage health = %q, want FAILED", got)
	}
	recent := h2.RecentErrors(10)
	if len(recent) == 0 || recent[0].Component != CompStorage {
		t.Fatalf("unwritable data dir: errors = %+v, want a storage error", recent)
	}
}
