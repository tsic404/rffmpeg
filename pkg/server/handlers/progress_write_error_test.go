package handlers_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	gorillaws "github.com/gorilla/websocket"

	"github.com/tsic404/rffmpeg/pkg/protocol"
	"github.com/tsic404/rffmpeg/pkg/server/websocket"
)

func TestJobProgressFailedWriteIsNotBroadcast(t *testing.T) {
	h, router, cleanup := setupTest(t)
	defer cleanup()

	registerTestWorker(t, router, []string{"libx264"})
	job, err := h.GetDB().CreateJob(`["in.mp4"]`, `["-c:v","libx264"]`, "out.mp4", false)
	if err != nil {
		t.Fatalf("CreateJob: %v", err)
	}
	if err := h.GetDB().AssignJobToWorker(job.ID, "test-worker-1"); err != nil {
		t.Fatalf("AssignJobToWorker: %v", err)
	}
	if _, err := h.GetDB().GetDB().Exec(`
		CREATE TRIGGER reject_progress_write
		BEFORE UPDATE OF progress_percent ON jobs
		WHEN NEW.progress_percent = 42
		BEGIN SELECT RAISE(ABORT, 'progress write failed'); END;
	`); err != nil {
		t.Fatalf("create abort trigger: %v", err)
	}

	hub := h.GetWSHub()
	h.StartWSHub()
	wsRouter := chi.NewRouter()
	wsRouter.Get("/ws/jobs/{jobId}", func(w http.ResponseWriter, r *http.Request) {
		websocket.HandleJobLogWithHub(hub, w, r)
	})
	wsSrv := httptest.NewServer(wsRouter)
	defer wsSrv.Close()

	conn, _, err := gorillaws.DefaultDialer.Dial(
		"ws"+strings.TrimPrefix(wsSrv.URL, "http")+"/ws/jobs/"+job.ID, nil)
	if err != nil {
		t.Fatalf("dial job log websocket: %v", err)
	}
	defer conn.Close()

	deadline := time.Now().Add(2 * time.Second)
	for hub.TotalClients() < 1 {
		if time.Now().After(deadline) {
			t.Fatal("websocket client was never registered with the hub")
		}
		time.Sleep(5 * time.Millisecond)
	}

	readProgress := func() float64 {
		t.Helper()
		until := time.Now().Add(2 * time.Second)
		for {
			if err := conn.SetReadDeadline(until); err != nil {
				t.Fatalf("set read deadline: %v", err)
			}
			_, data, err := conn.ReadMessage()
			if err != nil {
				t.Fatalf("no progress frame broadcast: %v", err)
			}
			var msg protocol.WSMessage
			if err := json.Unmarshal(data, &msg); err != nil || msg.Type != protocol.WSMsgProgress {
				continue
			}
			payload, _ := msg.Data.(map[string]interface{})
			percent, _ := payload["percent"].(float64)
			return percent
		}
	}

	reportJobProgress(t, router, job.ID, 10, 90)
	if got := readProgress(); got != 10 {
		t.Fatalf("first broadcast = %v, want 10", got)
	}

	// The DB write fails for 42. Even though the handler logs and returns 200,
	// subscribers must not see a value that was never stored.
	reportJobProgress(t, router, job.ID, 42, 60)
	reportJobProgress(t, router, job.ID, 20, 70)
	if got := readProgress(); got != 20 {
		t.Fatalf("broadcast after failed write = %v, want 20", got)
	}
	if got, _ := getJobProgress(t, router, job.ID); got != 20 {
		t.Fatalf("stored progress = %v, want 20", got)
	}
}
