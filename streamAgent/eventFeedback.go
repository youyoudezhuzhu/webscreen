package sagent

import (
	"iter"
	"log"
	"webscreen/sdriver"
)

// FeedbackEvents turns driver -> agent events (clipboard, text notifications)
// into the byte messages the browser expects on the DataChannel.
//
// The loop also watches sa.done: the driver never closes its control channel,
// so without it the (single) consumer goroutine created by the WebRTC manager
// stayed alive forever after every agent rebuild.
func (sa *Agent) FeedbackEvents() iter.Seq[[]byte] {
	return func(yield func([]byte) bool) {
		for {
			var event sdriver.Event
			select {
			case <-sa.done:
				return
			case event = <-sa.controlCh:
			}
			// log.Printf("[Agent] Received event: %+v", event)
			eType := event.Type()
			switch eType {
			case sdriver.EVENT_TYPE_RECEIVE_CLIPBOARD:
				ev, ok := event.(sdriver.SampleEvent)
				if !ok {
					continue
				}
				content := ev.GetContent()
				msg := make([]byte, 1+len(content))
				copy(msg[1:], content)
				msg[0] = byte(sdriver.EVENT_TYPE_RECEIVE_CLIPBOARD)
				if !yield(msg) {
					return
				}
			case sdriver.EVENT_TYPE_TEXT_MSG:
				ev, ok := event.(sdriver.TextMsgEvent)
				if !ok {
					continue
				}
				content := []byte(ev.Msg)
				msg := make([]byte, 1+len(content))
				copy(msg[1:], content)
				msg[0] = byte(sdriver.EVENT_TYPE_TEXT_MSG)
				if !yield(msg) {
					return
				}
			default:
				log.Printf("Unhandled event type in ReceiveEvent: %d", eType)
			}
		}
	}
}
