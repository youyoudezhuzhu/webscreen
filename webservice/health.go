package webservice

import (
	"fmt"
	"runtime"
	"sort"
	"sync"
	"time"
)

// AppVersion is the WebScreen build version.
//
// It is the single source of truth for "which build is actually running": the
// fnOS packaging scripts, the Android app and the web UI all read it back from
// /healthz, so an upgrade that did not take effect is immediately visible
// instead of looking like a mystery ("升级了但功能没变").
//
// Overridden at build time with
//
//	go build -ldflags "-X webscreen/webservice.AppVersion=1.4.0"
var AppVersion = "1.4.10"

// ServerState is the single authoritative lifecycle state of the service.
//
// The UI must display exactly this value and must never infer health from a
// PID: a live process that cannot serve HTTP or whose scrcpy agent died is not
// "running". Everything that changes state goes through healthRegistry.setState
// so the state always has a timestamp, a reason and a recorded transition.
type ServerState string

const (
	StateStopped    ServerState = "STOPPED"
	StateStarting   ServerState = "STARTING"
	StateRunning    ServerState = "RUNNING"
	StateDegraded   ServerState = "DEGRADED"
	StateRecovering ServerState = "RECOVERING"
	StateStopping   ServerState = "STOPPING"
	StateError      ServerState = "ERROR"
)

// ComponentState is the health of one independently observable subsystem.
type ComponentState string

const (
	CompUnknown  ComponentState = "UNKNOWN"
	CompOK       ComponentState = "OK"
	CompDegraded ComponentState = "DEGRADED"
	CompFailed   ComponentState = "FAILED"
	CompDisabled ComponentState = "DISABLED"
)

// Well-known component names. They are referenced by the diagnostics UI, so
// keep them stable.
const (
	CompHTTP     = "http"
	CompADB      = "adb"
	CompDevices  = "devices"
	CompScrcpy   = "scrcpy"
	CompVideo    = "video"
	CompAudio    = "audio"
	CompControl  = "control"
	CompWebRTC   = "webrtc"
	CompEncoder  = "encoder"
	CompStorage  = "storage"
	CompRoot     = "root"
	CompRecovery = "recovery"
)

const (
	maxHealthErrors     = 100
	maxStateTransitions = 30
	maxAuditEntries     = 300
)

// AuditEntry is one access-control relevant event (login, PIN change, control
// handover). It is the "访问日志" required for a remote-control server: without
// it an operator cannot tell who took control of a device or who tried to.
type AuditEntry struct {
	Time    time.Time `json:"time"`
	IP      string    `json:"ip"`
	Action  string    `json:"action"`
	Detail  string    `json:"detail,omitempty"`
	Success bool      `json:"success"`
}

// HealthError is one deduplicated error record. Repeated identical errors bump
// Count instead of flooding the ring buffer and the UI (requirement: 不得日志
// 刷屏). LastTime tracks the most recent occurrence.
type HealthError struct {
	Time      time.Time `json:"time"`
	LastTime  time.Time `json:"last_time"`
	Component string    `json:"component"`
	Message   string    `json:"message"`
	Count     int       `json:"count"`
}

// StateTransition records when and why the service changed state.
type StateTransition struct {
	Time    time.Time   `json:"time"`
	From    ServerState `json:"from"`
	To      ServerState `json:"to"`
	Reason  string      `json:"reason"`
	Message string      `json:"message,omitempty"`
}

type componentHealth struct {
	Name      string         `json:"name"`
	State     ComponentState `json:"state"`
	Message   string         `json:"message,omitempty"`
	Since     time.Time      `json:"since"`
	UpdatedAt time.Time      `json:"updated_at"`
	Details   map[string]any `json:"details,omitempty"`

	// FailCount counts consecutive transitions into FAILED/DEGRADED so the
	// recovery logic can apply exponential backoff instead of retrying forever.
	FailCount int `json:"fail_count"`
}

// healthRegistry is the process-wide health/state store. It is deliberately
// the only place that mutates ServerState.
type healthRegistry struct {
	mu sync.RWMutex

	startedAt time.Time
	state     ServerState
	stateAt   time.Time
	stateMsg  string

	comps map[string]*componentHealth

	errs     []*HealthError
	errIndex map[string]*HealthError

	transitions []StateTransition
	audit       []AuditEntry

	// recovery counters
	recoveryAttempts uint64
	recoverySuccess  uint64
	lastRecoveryAt   time.Time
}

func newHealthRegistry() *healthRegistry {
	now := time.Now()
	h := &healthRegistry{
		startedAt: now,
		state:     StateStopped,
		stateAt:   now,
		comps:     make(map[string]*componentHealth),
		errIndex:  make(map[string]*HealthError),
	}
	return h
}

// StartedAt is the process start time (used for uptime).
func (h *healthRegistry) StartedAt() time.Time {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.startedAt
}

// State returns the current server state.
func (h *healthRegistry) State() ServerState {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.state
}

// setState transitions the service state, recording the transition.
func (h *healthRegistry) setState(to ServerState, reason string, args ...any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.state == to {
		return
	}
	from := h.state
	now := time.Now()
	msg := fmt.Sprintf(reason, args...)
	h.transitions = append(h.transitions, StateTransition{Time: now, From: from, To: to, Reason: msg})
	if len(h.transitions) > maxStateTransitions {
		h.transitions = h.transitions[len(h.transitions)-maxStateTransitions:]
	}
	h.state = to
	h.stateAt = now
	h.stateMsg = msg
}

// StateSince returns when the current state was entered.
func (h *healthRegistry) StateSince() time.Time {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.stateAt
}

// SetComponent records the health of one subsystem. Details is optional
// key/value context shown in the diagnostics view.
func (h *healthRegistry) SetComponent(name string, state ComponentState, message string, details map[string]any) {
	if name == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	c, ok := h.comps[name]
	now := time.Now()
	if !ok {
		c = &componentHealth{Name: name, Since: now}
		h.comps[name] = c
	}
	if c.State != state {
		c.Since = now
		if state == CompFailed || state == CompDegraded {
			c.FailCount++
		} else if state == CompOK {
			c.FailCount = 0
		}
	}
	// Keep the previous message when nothing new is reported, so a healthy
	// component still shows the last reason it recovered from.
	if message != "" {
		c.Message = message
	}
	c.State = state
	c.UpdatedAt = now
	if details != nil {
		c.Details = details
	} else if state == CompOK {
		c.Details = nil
	}
}

// ComponentStateOf returns the state of a component (CompUnknown when absent).
func (h *healthRegistry) ComponentStateOf(name string) ComponentState {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if c, ok := h.comps[name]; ok {
		return c.State
	}
	return CompUnknown
}

// ClearComponent removes a component (e.g. a device that disappeared).
func (h *healthRegistry) ClearComponent(name string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.comps, name)
}

// RecordError stores an error with deduplication by (component, message).
func (h *healthRegistry) RecordError(component, message string) {
	if message == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	key := component + "\x00" + message
	now := time.Now()
	if e, ok := h.errIndex[key]; ok {
		e.Count++
		e.LastTime = now
		return
	}
	e := &HealthError{Time: now, LastTime: now, Component: component, Message: message, Count: 1}
	h.errs = append(h.errs, e)
	h.errIndex[key] = e
	if len(h.errs) > maxHealthErrors {
		// drop the oldest; rebuild the index lazily to stay correct
		old := h.errs[0]
		delete(h.errIndex, old.Component+"\x00"+old.Message)
		h.errs = h.errs[1:]
	}
}

// RecentErrors returns up to limit errors, newest first.
func (h *healthRegistry) RecentErrors(limit int) []HealthError {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if len(h.errs) == 0 {
		return nil
	}
	if limit <= 0 || limit > len(h.errs) {
		limit = len(h.errs)
	}
	out := make([]HealthError, 0, limit)
	for i := len(h.errs) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, *h.errs[i])
	}
	return out
}

// LastError returns the most recent error, if any.
func (h *healthRegistry) LastError() *HealthError {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if len(h.errs) == 0 {
		return nil
	}
	e := h.errs[len(h.errs)-1]
	cp := *e
	return &cp
}

// Audit records an access-control event (bounded ring, newest last).
func (h *healthRegistry) Audit(ip, action, detail string, success bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.audit = append(h.audit, AuditEntry{
		Time:    time.Now(),
		IP:      ip,
		Action:  action,
		Detail:  detail,
		Success: success,
	})
	if len(h.audit) > maxAuditEntries {
		h.audit = h.audit[len(h.audit)-maxAuditEntries:]
	}
}

// RecentAudit returns up to limit audit entries, newest first.
func (h *healthRegistry) RecentAudit(limit int) []AuditEntry {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if len(h.audit) == 0 {
		return nil
	}
	if limit <= 0 || limit > len(h.audit) {
		limit = len(h.audit)
	}
	out := make([]AuditEntry, 0, limit)
	for i := len(h.audit) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, h.audit[i])
	}
	return out
}

func (h *healthRegistry) noteRecoveryAttempt() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recoveryAttempts++
	h.lastRecoveryAt = time.Now()
}

func (h *healthRegistry) noteRecoverySuccess() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recoverySuccess++
}

// ComponentView is the JSON shape of one component in status/diagnostics.
type ComponentView struct {
	Name      string         `json:"name"`
	State     ComponentState `json:"state"`
	Message   string         `json:"message,omitempty"`
	Since     time.Time      `json:"since"`
	AgeMS     int64          `json:"age_ms"`
	FailCount int            `json:"fail_count"`
	Details   map[string]any `json:"details,omitempty"`
}

// components returns a sorted snapshot of all components.
func (h *healthRegistry) components() []ComponentView {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make([]ComponentView, 0, len(h.comps))
	now := time.Now()
	for _, c := range h.comps {
		out = append(out, ComponentView{
			Name:      c.Name,
			State:     c.State,
			Message:   c.Message,
			Since:     c.Since,
			AgeMS:     now.Sub(c.UpdatedAt).Milliseconds(),
			FailCount: c.FailCount,
			Details:   c.Details,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// anyComponentFailing reports whether a component is FAILED (used to derive the
// DEGRADED server state).
func (h *healthRegistry) anyComponentState(target ComponentState) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, c := range h.comps {
		if c.State == target {
			return true
		}
	}
	return false
}

// RefreshServerState derives RUNNING/DEGRADED/ERROR from the components while
// the service is live. Explicit states (STARTING/RECOVERING/STOPPING/STOPPED)
// are never overwritten here.
func (h *healthRegistry) refreshServerState() {
	h.mu.Lock()
	cur := h.state
	h.mu.Unlock()
	switch cur {
	case StateStarting, StateRecovering, StateStopping, StateStopped, StateError:
		return
	}
	if h.anyComponentState(CompFailed) {
		h.setState(StateDegraded, "one or more components failed")
		return
	}
	if h.anyComponentState(CompDegraded) {
		h.setState(StateDegraded, "one or more components degraded")
		return
	}
	h.setState(StateRunning, "all components healthy")
}

// HealthView is the minimal, unauthenticated liveness payload for /healthz.
// It must not leak device names, IPs or configuration.
type HealthView struct {
	Status        string  `json:"status"` // ok | degraded | error
	State         string  `json:"state"`
	Version       string  `json:"version"`
	UptimeSeconds float64 `json:"uptime_seconds"`
	Time          string  `json:"time"`
	// Home/DataDir are reported so that a mis-set HOME or data directory on
	// fnOS is diagnosable from the health endpoint alone.
	Home    string `json:"home,omitempty"`
	DataDir string `json:"data_dir,omitempty"`
	Mode    string `json:"mode"`
}

func (h *healthRegistry) healthView(home, dataDir, mode string) HealthView {
	h.mu.RLock()
	state := h.state
	started := h.startedAt
	h.mu.RUnlock()

	status := "ok"
	switch state {
	case StateError, StateStopped, StateStopping:
		status = "error"
	case StateDegraded, StateRecovering:
		status = "degraded"
	}
	return HealthView{
		Status:        status,
		State:         string(state),
		Version:       AppVersion,
		UptimeSeconds: time.Since(started).Seconds(),
		Time:          time.Now().Format(time.RFC3339),
		Home:          home,
		DataDir:       dataDir,
		Mode:          mode,
	}
}

// healthy reports whether the service should be considered "up" by an
// operational health check (fnOS, the Android app, CI).
func (h *healthRegistry) healthy() bool {
	switch h.State() {
	case StateRunning, StateDegraded, StateStarting, StateRecovering:
		return true
	}
	return false
}

// runtimeStats collects cheap process metrics for the diagnostics page. It is
// intentionally sampled on demand (not continuously) to keep idle CPU low.
type runtimeStats struct {
	Goroutines  int    `json:"goroutines"`
	HeapAllocMB uint64 `json:"heap_alloc_mb"`
	HeapInuseMB uint64 `json:"heap_inuse_mb"`
	NumGC       uint32 `json:"num_gc"`
	SysMB       uint64 `json:"sys_mb"`
	GoVersion   string `json:"go_version"`
	Platform    string `json:"platform"`
	NumCPU      int    `json:"num_cpu"`
}

func collectRuntimeStats() runtimeStats {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return runtimeStats{
		Goroutines:  runtime.NumGoroutine(),
		HeapAllocMB: m.HeapAlloc / (1024 * 1024),
		HeapInuseMB: m.HeapInuse / (1024 * 1024),
		NumGC:       m.NumGC,
		SysMB:       m.Sys / (1024 * 1024),
		GoVersion:   runtime.Version(),
		Platform:    runtime.GOOS + "/" + runtime.GOARCH,
		NumCPU:      runtime.NumCPU(),
	}
}
