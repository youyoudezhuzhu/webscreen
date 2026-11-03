package sagent

import (
	"bytes"
	"encoding/binary"
	"strings"
	"testing"
	"time"

	"webscreen/sdriver"
)

func thNewAgent(config AgentConfig) *Agent {
	if config.DeviceType == "" {
		config.DeviceType = DEVICE_TYPE_ANDROID
	}
	return New(config, nil, nil)
}

func TestAgentStatsCounters(t *testing.T) {
	sa := thNewAgent(AgentConfig{DeviceID: "R5CW7163HAM"})
	defer sa.Close()

	st := sa.Stats()
	if st.Alive {
		t.Fatal("a driver-less agent must not report Alive")
	}
	if st.VideoFrames != 0 || st.VideoBytes != 0 || st.AudioFrames != 0 {
		t.Fatalf("initial stats = %+v, want zero counters", st)
	}
	if !st.StartedAt.IsZero() {
		t.Fatalf("StartedAt = %v before Start, want zero", st.StartedAt)
	}

	// Simulate the counter updates the media pipeline performs without
	// starting a real driver (unit-testable part of streamAgent).
	sa.startTime = time.Now()
	sa.startedAtNano.Store(sa.startTime.UnixNano())
	sa.noteVideoFrame(100)
	sa.noteVideoFrame(50)
	sa.noteAudioFrame()

	st = sa.Stats()
	if st.VideoFrames != 2 || st.VideoBytes != 150 {
		t.Fatalf("video counters = %d frames / %d bytes, want 2/150", st.VideoFrames, st.VideoBytes)
	}
	if st.AudioFrames != 1 {
		t.Fatalf("audio frames = %d, want 1", st.AudioFrames)
	}
	if st.VideoAgeMS < 0 || st.VideoAgeMS > 5000 {
		t.Fatalf("VideoAgeMS = %d, want a small non-negative age", st.VideoAgeMS)
	}
	if st.FirstFrameMS < 0 || st.FirstFrameMS > 5000 {
		t.Fatalf("FirstFrameMS = %d, want a small non-negative value", st.FirstFrameMS)
	}
	if st.LastVideoFrameAt.IsZero() || st.LastAudioFrameAt.IsZero() {
		t.Fatalf("last frame timestamps not recorded: %+v", st)
	}

	sa.RecordError("pipeline %s: %d", "failed", 42)
	st = sa.Stats()
	if st.LastError != "pipeline failed: 42" {
		t.Fatalf("LastError = %q", st.LastError)
	}
	if st.LastErrorAt.IsZero() {
		t.Fatal("LastErrorAt not set after RecordError")
	}
}

func TestAgentCloseIsIdempotentAndStopsPipelines(t *testing.T) {
	sa := thNewAgent(AgentConfig{DeviceID: "SERIAL"})
	sa.Close()
	sa.Close() // must not panic (sync.Once)

	select {
	case <-sa.Done():
	default:
		t.Fatal("Done() channel must be closed after Close()")
	}
	if sa.Alive() {
		t.Fatal("closed agent must not report Alive")
	}
	// These must be safe no-ops on a closed driver-less agent.
	sa.PLIRequest()
	sa.Notify("hello")
}

func TestAgentHandleEventWithoutDriver(t *testing.T) {
	sa := thNewAgent(AgentConfig{DeviceID: "SERIAL"})
	defer sa.Close()

	// No driver => no capabilities => control events are rejected with an
	// error instead of panicking or being silently accepted.
	err := sa.HandleEvent([]byte{byte(sdriver.EVENT_TYPE_KEY), 0, 0, 4})
	if err == nil {
		t.Fatal("HandleEvent without a driver must return an error")
	}
}

func TestAgentEmptyDriverIntrospection(t *testing.T) {
	sa := thNewAgent(AgentConfig{DeviceID: "SERIAL"})
	defer sa.Close()

	if got := sa.GetMediaMeta(); got != (sdriver.MediaMeta{}) {
		t.Fatalf("GetMediaMeta() = %+v, want zero value", got)
	}
	if got := sa.Capabilities(); got != (sdriver.DriverCaps{}) {
		t.Fatalf("Capabilities() = %+v, want zero value", got)
	}
	video, audio := sa.GetCodecInfo()
	if video != "" || audio != "" {
		t.Fatalf("GetCodecInfo() = %q/%q, want empty", video, audio)
	}
}

func TestServeStreamsWithoutDriverAreSafe(t *testing.T) {
	sa := thNewAgent(AgentConfig{DeviceID: "SERIAL"})
	defer sa.Close()

	// Without a driver the channels are nil; the loops must return quickly
	// (recording an error) instead of blocking or panicking.
	done := make(chan struct{})
	go func() {
		sa.ServeVideoStream()
		sa.ServeAudioStream()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("ServeVideoStream/ServeAudioStream blocked without a driver")
	}
	if got := sa.Stats().LastError; got == "" {
		t.Fatal("missing driver channels must be recorded as an error")
	}
}

// thParseEvent is a helper that also asserts the expected event type.
func thParseEvent(t *testing.T, sa *Agent, raw []byte, want sdriver.EventType) sdriver.Event {
	t.Helper()
	ev, err := sa.parseEvent(raw)
	if err != nil {
		t.Fatalf("parseEvent(% x) returned error: %v", raw, err)
	}
	if ev == nil {
		t.Fatalf("parseEvent(% x) returned nil event", raw)
	}
	if got := ev.Type(); got != want {
		t.Fatalf("parseEvent(% x) type = %#x, want %#x", raw, got, want)
	}
	return ev
}

func TestParseEvent(t *testing.T) {
	sa := thNewAgent(AgentConfig{DeviceID: "SERIAL"})
	defer sa.Close()

	if _, err := sa.parseEvent(nil); err == nil {
		t.Fatal("empty event must be rejected")
	}
	if _, err := sa.parseEvent([]byte{0x55}); err == nil {
		t.Fatal("unknown event type must be rejected")
	}

	// Key event: [type][action][keycode hi][keycode lo]
	ev := thParseEvent(t, sa, []byte{byte(sdriver.EVENT_TYPE_KEY), 1, 0x00, 0x04}, sdriver.EVENT_TYPE_KEY)
	key, ok := ev.(*sdriver.KeyEvent)
	if !ok {
		t.Fatalf("event type = %T, want *sdriver.KeyEvent", ev)
	}
	if key.Action != 1 || key.KeyCode != 4 {
		t.Fatalf("key event = %+v", key)
	}

	// Rotate and IDR request are command events with no payload.
	thParseEvent(t, sa, []byte{byte(sdriver.EVENT_TYPE_ROTATE)}, sdriver.EVENT_TYPE_ROTATE)
	idr := thParseEvent(t, sa, []byte{byte(sdriver.EVENT_TYPE_REQ_IDR)}, sdriver.EVENT_TYPE_REQ_IDR)
	if _, ok := idr.(*sdriver.IDRReqEvent); !ok {
		t.Fatalf("IDR event type = %T", idr)
	}

	// Get-clipboard: a 1-byte message used to index raw[1] and panic inside a
	// Pion goroutine (killing the whole process) - it must now be an error.
	if _, err := sa.parseEvent([]byte{byte(sdriver.EVENT_TYPE_GET_CLIPBOARD)}); err == nil {
		t.Fatal("truncated get-clipboard event must be rejected instead of panicking")
	}
	get := thParseEvent(t, sa, []byte{byte(sdriver.EVENT_TYPE_GET_CLIPBOARD), sdriver.COPY_KEY_COPY}, sdriver.EVENT_TYPE_GET_CLIPBOARD)
	if c, ok := get.(*sdriver.GetClipboardEvent); !ok || c.CopyKey != sdriver.COPY_KEY_COPY {
		t.Fatalf("get clipboard event = %+v", get)
	}

	// Set-clipboard: [type][seq 8][paste 1][len 4][text]
	var setClip bytes.Buffer
	setClip.WriteByte(byte(sdriver.EVENT_TYPE_SET_CLIPBOARD))
	var seq [8]byte
	binary.BigEndian.PutUint64(seq[:], 7)
	setClip.Write(seq[:])
	setClip.WriteByte(1)
	var textLen [4]byte
	binary.BigEndian.PutUint32(textLen[:], 5)
	setClip.Write(textLen[:])
	setClip.WriteString("hello")
	ev = thParseEvent(t, sa, setClip.Bytes(), sdriver.EVENT_TYPE_SET_CLIPBOARD)
	set, ok := ev.(*sdriver.SetClipboardEvent)
	if !ok {
		t.Fatalf("set clipboard event type = %T", ev)
	}
	if set.Sequence != 7 || !set.Paste || string(set.Content) != "hello" {
		t.Fatalf("set clipboard event = %+v", set)
	}
	// Truncated text must be rejected, not sliced out of range.
	if _, err := sa.parseEvent(setClip.Bytes()[:len(setClip.Bytes())-1]); err == nil {
		t.Fatal("truncated set-clipboard event must be rejected")
	}

	// UHID create: [type][id 2][vendor 2][product 2][namelen 1][name][desclen 2][desc]
	var uhid bytes.Buffer
	uhid.WriteByte(byte(sdriver.EVENT_TYPE_UHID_CREATE))
	uhid.Write([]byte{0x00, 0x07})       // id 7
	uhid.Write([]byte{0x12, 0x34})       // vendor 0x1234
	uhid.Write([]byte{0x56, 0x78})       // product 0x5678
	uhid.WriteByte(3)                    // name length
	uhid.WriteString("kbd")              // name
	uhid.Write([]byte{0x00, 0x02})       // report descriptor length 2
	uhid.Write([]byte{0xAA, 0xBB})       // report descriptor
	ev = thParseEvent(t, sa, uhid.Bytes(), sdriver.EVENT_TYPE_UHID_CREATE)
	create, ok := ev.(*sdriver.UHIDCreateEvent)
	if !ok {
		t.Fatalf("uhid create event type = %T", ev)
	}
	if create.ID != 7 || create.VendorID != 0x1234 || create.ProductID != 0x5678 {
		t.Fatalf("uhid create ids = %+v", create)
	}
	if !strings.HasSuffix(string(create.Name), "kbd") || create.NameSize != uint8(len(create.Name)) {
		t.Fatalf("uhid create name = %q", create.Name)
	}
	if create.ReportDescSize != 2 || !bytes.Equal(create.ReportDesc, []byte{0xAA, 0xBB}) {
		t.Fatalf("uhid create report descriptor = %+v", create)
	}
	if _, err := sa.parseEvent(uhid.Bytes()[:5]); err == nil {
		t.Fatal("truncated uhid create event must be rejected")
	}

	// UHID input: [type][id 2][size 2][data]
	var uhidInput bytes.Buffer
	uhidInput.WriteByte(byte(sdriver.EVENT_TYPE_UHID_INPUT))
	uhidInput.Write([]byte{0x00, 0x07})
	uhidInput.Write([]byte{0x00, 0x03})
	uhidInput.WriteString("abc")
	ev = thParseEvent(t, sa, uhidInput.Bytes(), sdriver.EVENT_TYPE_UHID_INPUT)
	input, ok := ev.(*sdriver.UHIDInputEvent)
	if !ok || input.ID != 7 || input.Size != 3 || string(input.Data) != "abc" {
		t.Fatalf("uhid input event = %+v", ev)
	}
	if _, err := sa.parseEvent(uhidInput.Bytes()[:4]); err == nil {
		t.Fatal("truncated uhid input event must be rejected")
	}

	// UHID destroy: [type][id 2]
	thParseEvent(t, sa, []byte{byte(sdriver.EVENT_TYPE_UHID_DESTROY), 0x00, 0x07}, sdriver.EVENT_TYPE_UHID_DESTROY)
	if _, err := sa.parseEvent([]byte{byte(sdriver.EVENT_TYPE_UHID_DESTROY), 0x00}); err == nil {
		t.Fatal("truncated uhid destroy event must be rejected")
	}

	// Malformed fixed-length pointer events are rejected before the code
	// touches the (nil) driver's media metadata.
	for _, raw := range [][]byte{
		{byte(sdriver.EVENT_TYPE_TOUCH), 0},
		{byte(sdriver.EVENT_TYPE_MOUSE), 0},
		{byte(sdriver.EVENT_TYPE_SCROLL), 0},
	} {
		if _, err := sa.parseEvent(raw); err == nil {
			t.Fatalf("truncated event % x must be rejected", raw)
		}
	}
}
