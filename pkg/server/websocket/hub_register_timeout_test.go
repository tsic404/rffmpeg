package websocket

import (
	"testing"
	"time"
)

func TestHub_RegisterAndUnregisterDoNotBlockWhenLoopDown(t *testing.T) {
	h := NewHub() // Run intentionally NOT started

	// Exhaust both queues so a send into either would block forever without
	// the hub's bounded-send timeout.
	for range cap(h.register) {
		h.register <- &Client{}
	}
	for range cap(h.unregister) {
		h.unregister <- &Client{}
	}

	registerClient := newTestClient(t, h, "job-stalled")
	done := make(chan string, 2)
	go func() {
		h.Register(registerClient)
		done <- "register"
	}()
	go func() {
		h.Unregister(&Client{})
		done <- "unregister"
	}()

	for range 2 {
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("Register/Unregister blocked with no Run loop draining the queue")
		}
	}

	// A registration that never reached the loop must close its client so the
	// handler's pumps cannot leak an unregistered connection.
	select {
	case _, ok := <-registerClient.send:
		if ok {
			t.Fatal("client send channel still open after registration timed out")
		}
	case <-time.After(time.Second):
		t.Fatal("client was not closed after registration timed out")
	}
}
