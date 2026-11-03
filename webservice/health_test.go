package webservice

import (
	"runtime"
	"testing"
	"time"
)

// thStateSnapshot reads the registry fields under its lock (tests run in a
// single goroutine but the type is documented as lock-protected, so take the
// lock to keep the race detector honest if a test ever spawns goroutines).
func thStateSnapshot(h *healthRegistry) (state ServerState, msg string, transitions []StateTransition, errs []*HealthError, audit []AuditEntry) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	transitions = append(transitions, h.transitions...)
	errs = append(errs, h.errs...)
	audit = append(audit, h.audit...)
	return h.state, h.stateMsg, transitions, errs, audit
}

func thComponentSnap(h *healthRegistry, name string) (componentHealth, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	c, ok := h.comps[name]
	if !ok {
		return componentHealth{}, false
	}
	return *c, true
}

func TestHealthRegistryInitialState(t *testing.T) {
	before := time.Now()
	h := newHealthRegistry()
	after := time.Now()

	if got := h.State(); got != StateStopped {
		t.Fatalf("initial state = %q, want %q", got, StateStopped)
	}
	if h.healthy() {
		t.Fatal("a STOPPED service must not be reported as healthy")
	}
	started := h.StartedAt()
	if started.Before(before.Add(-time.Second)) || started.After(after.Add(time.Second)) {
		t.Fatalf("StartedAt() = %v, expected between %v and %v", started, before, after)
	}
	since := h.StateSince()
	if since.Before(started) {
		t.Fatalf("StateSince() %v is before StartedAt() %v", since, started)
	}
	if got := h.ComponentStateOf("never-registered"); got != CompUnknown {
		t.Fatalf("ComponentStateOf(unknown) = %q, want %q", got, CompUnknown)
	}
	if got := h.components(); len(got) != 0 {
		t.Fatalf("components() = %v, want empty", got)
	}
	if got := h.RecentErrors(10); len(got) != 0 {
		t.Fatalf("RecentErrors() = %v, want empty", got)
	}
	if got := h.LastError(); got != nil {
		t.Fatalf("LastError() = %v, want nil", got)
	}
}

func TestHealthRegistryStateTransitions(t *testing.T) {
	h := newHealthRegistry()

	h.setState(StateStarting, "booting %s", "now")
	h.setState(StateStarting, "duplicate must be ignored")
	state, msg, transitions, _, _ := thStateSnapshot(h)
	if state != StateStarting {
		t.Fatalf("state = %q, want STARTING", state)
	}
	if len(transitions) != 1 {
		t.Fatalf("got %d transitions, want 1 (setting the same state twice must not append)", len(transitions))
	}
	if transitions[0].From != StateStopped || transitions[0].To != StateStarting {
		t.Fatalf("transition = %+v, want STOPPED -> STARTING", transitions[0])
	}
	if transitions[0].Reason != "booting now" {
		t.Fatalf("transition reason = %q, want formatted %q", transitions[0].Reason, "booting now")
	}
	if msg != "booting now" {
		t.Fatalf("stateMsg = %q, want %q", msg, "booting now")
	}
	if !h.healthy() {
		t.Fatal("STARTING must be treated as healthy (the process can still come up)")
	}

	h.setState(StateRunning, "ready")
	state, _, transitions, _, _ = thStateSnapshot(h)
	if state != StateRunning {
		t.Fatalf("state = %q, want RUNNING", state)
	}
	if len(transitions) != 2 {
		t.Fatalf("got %d transitions, want 2", len(transitions))
	}
	if transitions[1].From != StateStarting || transitions[1].To != StateRunning {
		t.Fatalf("transition = %+v, want STARTING -> RUNNING", transitions[1])
	}
}

func TestHealthRegistryTransitionRingIsBounded(t *testing.T) {
	h := newHealthRegistry()
	states := []ServerState{StateRunning, StateDegraded, StateError, StateStarting, StateRecovering}
	for i := 0; i < 40; i++ {
		h.setState(states[i%len(states)], "step %d", i)
	}
	state, _, transitions, _, _ := thStateSnapshot(h)
	if len(transitions) != maxStateTransitions {
		t.Fatalf("got %d transitions, want the ring to be capped at %d", len(transitions), maxStateTransitions)
	}
	if transitions[len(transitions)-1].To != state {
		t.Fatalf("last transition target %q != current state %q", transitions[len(transitions)-1].To, state)
	}
}

func TestHealthRegistryComponentAggregation(t *testing.T) {
	h := newHealthRegistry()

	h.SetComponent("", CompOK, "ignored", nil)
	if got := h.components(); len(got) != 0 {
		t.Fatalf("empty component name must be ignored, got %v", got)
	}

	h.SetComponent(CompHTTP, CompOK, "", nil)
	c, ok := thComponentSnap(h, CompHTTP)
	if !ok || c.State != CompOK || c.FailCount != 0 {
		t.Fatalf("http component = %+v ok=%v, want state OK fail_count 0", c, ok)
	}
	sinceOK := c.Since

	// OK -> DEGRADED counts one consecutive failure.
	h.SetComponent(CompHTTP, CompDegraded, "slow", map[string]any{"rtt_ms": 40})
	c, _ = thComponentSnap(h, CompHTTP)
	if c.State != CompDegraded || c.FailCount != 1 {
		t.Fatalf("after DEGRADED: state=%q fail_count=%d, want DEGRADED/1", c.State, c.FailCount)
	}
	if c.Details["rtt_ms"] != 40 {
		t.Fatalf("details not stored: %+v", c.Details)
	}
	if !c.Since.After(sinceOK) && !c.Since.Equal(sinceOK) {
		t.Fatalf("Since must be refreshed on state change")
	}

	// Staying in the same failing state must not bump the counter again.
	h.SetComponent(CompHTTP, CompDegraded, "still slow", nil)
	c, _ = thComponentSnap(h, CompHTTP)
	if c.FailCount != 1 {
		t.Fatalf("same-state update bumped fail_count to %d, want 1", c.FailCount)
	}
	if c.Message != "still slow" {
		t.Fatalf("message = %q, want %q", c.Message, "still slow")
	}

	// DEGRADED -> FAILED counts another consecutive failure.
	h.SetComponent(CompHTTP, CompFailed, "dead", nil)
	c, _ = thComponentSnap(h, CompHTTP)
	if c.FailCount != 2 {
		t.Fatalf("fail_count after FAILED = %d, want 2", c.FailCount)
	}

	// Recovery resets the counter and clears details for OK.
	h.SetComponent(CompHTTP, CompOK, "", nil)
	c, _ = thComponentSnap(h, CompHTTP)
	if c.FailCount != 0 {
		t.Fatalf("fail_count after recovery = %d, want 0", c.FailCount)
	}
	if c.Details != nil {
		t.Fatalf("details must be cleared on OK, got %+v", c.Details)
	}
	if c.Message != "dead" {
		t.Fatalf("message = %q, want the last failure message to be retained (%q)", c.Message, "dead")
	}

	// components() is sorted by name.
	h.SetComponent(CompWebRTC, CompOK, "", nil)
	h.SetComponent(CompADB, CompFailed, "adb gone", nil)
	views := h.components()
	want := []string{CompADB, CompHTTP, CompWebRTC}
	if len(views) != len(want) {
		t.Fatalf("components() = %v, want %d entries", views, len(want))
	}
	for i, name := range want {
		if views[i].Name != name {
			t.Fatalf("components()[%d].Name = %q, want %q (must be sorted)", i, views[i].Name, name)
		}
		if views[i].AgeMS < 0 {
			t.Fatalf("component %s has negative age %d", name, views[i].AgeMS)
		}
	}

	h.ClearComponent(CompHTTP)
	if got := h.ComponentStateOf(CompHTTP); got != CompUnknown {
		t.Fatalf("after ClearComponent: %q, want UNKNOWN", got)
	}
}

func TestHealthRegistryRefreshServerState(t *testing.T) {
	h := newHealthRegistry()

	// Explicit lifecycle states must never be overwritten by the aggregator.
	for _, explicit := range []ServerState{StateStarting, StateRecovering, StateStopping, StateStopped, StateError} {
		h2 := newHealthRegistry()
		if explicit != StateStopped {
			h2.setState(explicit, "explicit")
		}
		h2.SetComponent(CompVideo, CompOK, "", nil)
		h2.refreshServerState()
		if got := h2.State(); got != explicit {
			t.Fatalf("refreshServerState overwrote explicit state %q with %q", explicit, got)
		}
	}

	h.setState(StateRunning, "ready")
	h.SetComponent(CompHTTP, CompOK, "", nil)
	h.SetComponent(CompVideo, CompOK, "", nil)
	h.refreshServerState()
	if got := h.State(); got != StateRunning {
		t.Fatalf("all components OK -> state %q, want RUNNING", got)
	}

	// A FAILED component degrades the service.
	h.SetComponent(CompVideo, CompFailed, "no frames", nil)
	h.refreshServerState()
	if got := h.State(); got != StateDegraded {
		t.Fatalf("FAILED component -> state %q, want DEGRADED", got)
	}
	if !h.healthy() {
		t.Fatal("DEGRADED must still be healthy for /healthz")
	}
	if got := h.healthView("", "", "nas").Status; got != "degraded" {
		t.Fatalf("healthView status = %q, want degraded", got)
	}

	// A DEGRADED component degrades the service too.
	h.SetComponent(CompVideo, CompDegraded, "stalled", nil)
	h.refreshServerState()
	if got := h.State(); got != StateDegraded {
		t.Fatalf("DEGRADED component -> state %q, want DEGRADED", got)
	}

	// Recovery returns to RUNNING and records the transition.
	h.SetComponent(CompVideo, CompOK, "", nil)
	h.refreshServerState()
	if got := h.State(); got != StateRunning {
		t.Fatalf("recovered component -> state %q, want RUNNING", got)
	}
	_, _, transitions, _, _ := thStateSnapshot(h)
	last := transitions[len(transitions)-1]
	if last.From != StateDegraded || last.To != StateRunning {
		t.Fatalf("last transition = %s -> %s, want DEGRADED -> RUNNING", last.From, last.To)
	}
}

func TestHealthRegistryErrorDeduplication(t *testing.T) {
	h := newHealthRegistry()

	h.RecordError(CompVideo, "") // empty message is ignored
	if got := h.RecentErrors(10); len(got) != 0 {
		t.Fatalf("empty error message must be ignored, got %v", got)
	}

	h.RecordError(CompVideo, "video stalled")
	first := h.LastError()
	if first == nil || first.Count != 1 || first.Component != CompVideo || first.Message != "video stalled" {
		t.Fatalf("first error = %+v", first)
	}
	firstTime := first.Time

	time.Sleep(time.Millisecond)
	h.RecordError(CompVideo, "video stalled")
	h.RecordError(CompVideo, "video stalled")
	_, _, _, errs, _ := thStateSnapshot(h)
	if len(errs) != 1 {
		t.Fatalf("got %d error entries, want 1 (identical errors must be deduplicated)", len(errs))
	}
	if errs[0].Count != 3 {
		t.Fatalf("error count = %d, want 3", errs[0].Count)
	}
	if !errs[0].LastTime.After(errs[0].Time) {
		t.Fatalf("LastTime %v must advance past Time %v", errs[0].LastTime, errs[0].Time)
	}
	if !errs[0].Time.Equal(firstTime) {
		t.Fatalf("deduplicated error must keep its first occurrence time")
	}

	// Same message from a different component is a distinct record.
	h.RecordError(CompADB, "video stalled")
	recent := h.RecentErrors(10)
	if len(recent) != 2 {
		t.Fatalf("got %d errors, want 2", len(recent))
	}
	if recent[0].Component != CompADB {
		t.Fatalf("RecentErrors()[0].Component = %q, want newest first (%q)", recent[0].Component, CompADB)
	}
	if got := h.LastError(); got == nil || got.Component != CompADB {
		t.Fatalf("LastError() = %+v, want the most recent (adb) error", got)
	}
	if got := h.RecentErrors(1); len(got) != 1 || got[0].Component != CompADB {
		t.Fatalf("RecentErrors(1) = %v", got)
	}
	if got := h.RecentErrors(-1); len(got) != 2 {
		t.Fatalf("RecentErrors(-1) must return all, got %d", len(got))
	}
}

func TestHealthRegistryErrorRingIsBounded(t *testing.T) {
	h := newHealthRegistry()
	for i := 0; i < maxHealthErrors+5; i++ {
		h.RecordError(CompVideo, "error-"+string(rune('A'+i%26))+"-"+itoa(i))
	}
	_, _, _, errs, _ := thStateSnapshot(h)
	if len(errs) != maxHealthErrors {
		t.Fatalf("got %d error entries, want the ring capped at %d", len(errs), maxHealthErrors)
	}
	if errs[0].Message != "error-F-5" {
		t.Fatalf("oldest retained error = %q, want %q", errs[0].Message, "error-F-5")
	}

	// Re-recording a message whose entry was evicted must create a fresh
	// record instead of updating a stale pointer that is no longer in the ring.
	h.RecordError(CompVideo, "error-A-0")
	recent := h.RecentErrors(1)
	if len(recent) != 1 || recent[0].Message != "error-A-0" || recent[0].Count != 1 {
		t.Fatalf("re-recorded evicted error = %+v, want count 1", recent)
	}
	_, _, _, errs, _ = thStateSnapshot(h)
	if len(errs) != maxHealthErrors {
		t.Fatalf("ring size = %d, want %d", len(errs), maxHealthErrors)
	}
}

func TestHealthRegistryAudit(t *testing.T) {
	h := newHealthRegistry()
	h.Audit("127.0.0.1", "auth.login", "PIN accepted", true)
	h.Audit("10.0.0.2", "control.take", "android_x_0", false)

	recent := h.RecentAudit(10)
	if len(recent) != 2 {
		t.Fatalf("RecentAudit = %v, want 2 entries", recent)
	}
	if recent[0].IP != "10.0.0.2" || recent[0].Action != "control.take" || recent[0].Success {
		t.Fatalf("RecentAudit()[0] = %+v, want newest first", recent[0])
	}
	if recent[1].IP != "127.0.0.1" || !recent[1].Success {
		t.Fatalf("RecentAudit()[1] = %+v", recent[1])
	}
	if got := h.RecentAudit(1); len(got) != 1 || got[0].IP != "10.0.0.2" {
		t.Fatalf("RecentAudit(1) = %v", got)
	}
	if got := h.RecentAudit(0); len(got) != 2 {
		t.Fatalf("RecentAudit(0) must return all, got %d", len(got))
	}

	for i := 0; i < maxAuditEntries+10; i++ {
		h.Audit("127.0.0.1", "noise", "", false)
	}
	_, _, _, _, audit := thStateSnapshot(h)
	if len(audit) != maxAuditEntries {
		t.Fatalf("audit ring = %d entries, want %d", len(audit), maxAuditEntries)
	}
}

func TestHealthRegistryRecoveryCounters(t *testing.T) {
	h := newHealthRegistry()
	h.noteRecoveryAttempt()
	h.noteRecoveryAttempt()
	h.noteRecoverySuccess()

	h.mu.RLock()
	attempts, success, last := h.recoveryAttempts, h.recoverySuccess, h.lastRecoveryAt
	h.mu.RUnlock()
	if attempts != 2 || success != 1 {
		t.Fatalf("recovery counters = %d/%d, want 2/1", attempts, success)
	}
	if last.IsZero() {
		t.Fatal("lastRecoveryAt must be set after an attempt")
	}
}

func TestHealthViewStatusMapping(t *testing.T) {
	cases := []struct {
		state    ServerState
		status   string
		healthy  bool
		httpCode string
	}{
		{StateStopped, "error", false, "503"},
		{StateStopping, "error", false, "503"},
		{StateError, "error", false, "503"},
		{StateStarting, "ok", true, "200"},
		{StateRunning, "ok", true, "200"},
		{StateDegraded, "degraded", true, "200"},
		{StateRecovering, "degraded", true, "200"},
	}
	for _, tc := range cases {
		h := newHealthRegistry()
		h.setState(tc.state, "test")
		view := h.healthView("/home/webscreen", "/data/webscreen", "nas")
		if view.Status != tc.status {
			t.Errorf("state %s: status = %q, want %q", tc.state, view.Status, tc.status)
		}
		if view.State != string(tc.state) {
			t.Errorf("state %s: view.State = %q", tc.state, view.State)
		}
		if got := h.healthy(); got != tc.healthy {
			t.Errorf("state %s: healthy = %v, want %v", tc.state, got, tc.healthy)
		}
		if view.Version != AppVersion {
			t.Errorf("state %s: version = %q, want %q", tc.state, view.Version, AppVersion)
		}
		if view.Mode != "nas" || view.Home != "/home/webscreen" || view.DataDir != "/data/webscreen" {
			t.Errorf("state %s: unexpected view %+v", tc.state, view)
		}
		if view.UptimeSeconds < 0 {
			t.Errorf("state %s: negative uptime %v", tc.state, view.UptimeSeconds)
		}
		if _, err := time.Parse(time.RFC3339, view.Time); err != nil {
			t.Errorf("state %s: time %q is not RFC3339: %v", tc.state, view.Time, err)
		}
	}
}

func TestCollectRuntimeStats(t *testing.T) {
	stats := collectRuntimeStats()
	if stats.Goroutines <= 0 {
		t.Fatalf("goroutines = %d, want > 0", stats.Goroutines)
	}
	if stats.GoVersion != runtime.Version() {
		t.Fatalf("go_version = %q, want %q", stats.GoVersion, runtime.Version())
	}
	if want := runtime.GOOS + "/" + runtime.GOARCH; stats.Platform != want {
		t.Fatalf("platform = %q, want %q", stats.Platform, want)
	}
	if stats.NumCPU <= 0 {
		t.Fatalf("num_cpu = %d, want > 0", stats.NumCPU)
	}
}

// itoa avoids strconv in this file to keep the imports minimal.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	neg := n < 0
	if neg {
		n = -n
	}
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
