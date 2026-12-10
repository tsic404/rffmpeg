package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tsic404/rffmpeg/pkg/cli/client"
	"github.com/tsic404/rffmpeg/pkg/cli/config"
	"github.com/tsic404/rffmpeg/pkg/protocol"
)

// TestRunRemoteInput__skipsUploadAndKeepsTokenOutOfStderr pins AC-32 and
// AC-28 on the submit path: an http(s) input is handed to the worker as the
// URL (no upload request), the banner is printed without the token, and the
// credential travels only in the Authorization header.
func TestRunRemoteInput__skipsUploadAndKeepsTokenOutOfStderr(t *testing.T) {
	isolateRunEnvironment(t)
	const token = "SECRET-TOKEN"
	const remoteURL = "https://media.example.test/in.mp4"

	var uploadCalls int32
	var submitAuth string
	submitBody := make(chan []byte, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case client.HealthEndpoint:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		case client.UploadEndpoint:
			atomic.AddInt32(&uploadCalls, 1)
			http.Error(w, "remote inputs must not be uploaded", http.StatusInternalServerError)
		case client.JobsEndpoint:
			submitAuth = r.Header.Get("Authorization")
			body, _ := io.ReadAll(r.Body)
			submitBody <- body
			http.Error(w, "submit rejected by the mock", http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	t.Setenv(config.EnvServerURL, srv.URL)
	t.Setenv(config.EnvToken, token)
	orig := os.Args
	defer func() { os.Args = orig }()
	os.Args = []string{"rffmpeg", "-i", remoteURL, "-c:v", "libx264", "out.mp4"}

	code := ExitSuccess
	stderr := captureStderr(func() { code = run() })

	if code != ExitError {
		t.Errorf("run() with a rejected submit = %d, want %d", code, ExitError)
	}
	if got := atomic.LoadInt32(&uploadCalls); got != 0 {
		t.Errorf("upload requests = %d, want 0 (the worker pulls the URL)", got)
	}
	if !strings.Contains(stderr, "Using remote input: "+remoteURL) {
		t.Errorf("stderr = %q, want the remote-input notice", stderr)
	}
	if strings.Contains(stderr, token) {
		t.Errorf("stderr carries the token: %q", stderr)
	}
	if submitAuth != "Bearer "+token {
		t.Errorf("submit Authorization = %q, want the bearer credential", submitAuth)
	}

	select {
	case body := <-submitBody:
		var req protocol.JobSubmitRequest
		if err := json.Unmarshal(body, &req); err != nil {
			t.Fatalf("decode submit body: %v", err)
		}
		if len(req.InputFiles) != 1 || req.InputFiles[0] != remoteURL {
			t.Errorf("submitted input_files = %v, want [%s]", req.InputFiles, remoteURL)
		}
		if strings.Contains(string(body), token) {
			t.Errorf("submit body carries the token: %s", body)
		}
	default:
		t.Fatal("no job submission reached the server")
	}
}
