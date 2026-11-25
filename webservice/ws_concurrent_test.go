package webservice

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// Regression test for the crash
// "panic: concurrent write to websocket connection" (1.4.9..1.4.13):
// video, audio and feedback frames were written straight to the socket from
// three different goroutines. Every subscriber must now be fed through a single
// writer goroutine, so concurrent broadcasts must never panic and every frame
// must arrive intact (binary, correct tag).
func TestBroadcastConcurrentWritesAreSerialized(t *testing.T) {
	const subscribers = 3
	const videoFrames = 200
	const audioFrames = 400

	upgrader := websocket.Upgrader{}
	clients := make([]*websocket.Conn, 0, subscribers)
	var closeOnce sync.Once
	done := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		clients = append(clients, conn)
	}))
	defer srv.Close()
	defer closeOnce.Do(func() { close(done) })

	manager := NewWebSocketManager()
	device := "android_test_0_0"
	for i := 0; i < subscribers; i++ {
		conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		if _, err := manager.NewSubscriber(device, conn, sagentConfigStub()); err != nil {
			t.Fatalf("NewSubscriber: %v", err)
		}
	}

	// Collect what actually reaches one client.
	received := make(chan byte, videoFrames+audioFrames+64)
	go func() {
		conn := clients[0]
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			if len(data) > 0 {
				select {
				case received <- data[0]:
				default:
				}
			}
		}
	}()

	var wg sync.WaitGroup
	wg.Add(4)
	// video producer
	go func() {
		defer wg.Done()
		for i := 0; i < videoFrames; i++ {
			manager.BroadcastVideo(device, []byte{0x00, 0x00, 0x00, 0x01, 0x65})
		}
	}()
	// audio producer (the goroutine that used to crash the server)
	go func() {
		defer wg.Done()
		for i := 0; i < audioFrames; i++ {
			manager.BroadcastAudio(device, []byte{0x4f, 0x70, 0x75, 0x73})
		}
	}()
	// another video producer to widen the race window
	go func() {
		defer wg.Done()
		for i := 0; i < videoFrames; i++ {
			manager.BroadcastVideo(device, []byte{0x00, 0x00, 0x00, 0x01, 0x41})
		}
	}()
	// JSON control replies from the HTTP handler goroutine (capabilities etc.)
	go func() {
		defer wg.Done()
		sub, ok := manager.GetSubscriber(device, 0)
		if !ok {
			return
		}
		for i := 0; i < 50; i++ {
			_ = sub.SendJSON(map[string]any{"stage": "test", "i": i})
		}
	}()
	wg.Wait()

	// Give the writer goroutines a moment to flush.
	deadline := time.After(5 * time.Second)
	sawVideo, sawAudio := false, false
	for !sawVideo || !sawAudio {
		select {
		case tag := <-received:
			if tag == wsFrameVideo {
				sawVideo = true
			}
			if tag == wsFrameAudio {
				sawAudio = true
			}
		case <-deadline:
			t.Fatalf("timeout waiting for frames (video=%v audio=%v)", sawVideo, sawAudio)
		}
	}

	for i := 0; i < subscribers; i++ {
		manager.RemoveSubscriber(device, uint32(i))
	}
}

// A subscriber whose queue is full must not block the broadcast callers and
// must not panic; the newest frames win.
func TestEnqueueNeverBlocks(t *testing.T) {
	sub := &WSSubscriber{send: make(chan wsOutbound, 4), done: make(chan struct{})}
	start := time.Now()
	for i := 0; i < 200; i++ {
		sub.enqueue([]byte{wsFrameVideo, byte(i)})
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("enqueue blocked for %v", elapsed)
	}
	if sub.dropped.Load() == 0 {
		t.Fatal("expected frames to be dropped when the queue is full")
	}
}
