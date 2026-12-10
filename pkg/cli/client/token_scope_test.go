package client

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tsic404/rffmpeg/pkg/protocol"
)

// TestSubmitJob__sendsTokenOnlyInAuthorizationHeader pins AC-28's argument and
// job-object side: the credential travels in the Authorization header, never
// in the submitted job arguments or request body, so a job row or a log of it
// cannot disclose the token.
func TestSubmitJob__sendsTokenOnlyInAuthorizationHeader(t *testing.T) {
	const token = "SUPER-SECRET-TOKEN"
	var gotAuth string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/jobs" {
			http.NotFound(w, r)
			return
		}
		gotAuth = r.Header.Get("Authorization")
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(protocol.JobSubmitResponse{JobID: "job-1"})
	}))
	defer srv.Close()

	c := New(srv.URL, token)
	args := []string{"-i", "<INPUT_FILE>", "-c:v", "libx264", "-preset", "fast"}
	jobID, err := c.SubmitJob([]string{"file-1"}, args, "out.mp4", false)
	if err != nil {
		t.Fatalf("SubmitJob: %v", err)
	}
	if jobID != "job-1" {
		t.Errorf("jobID = %q, want job-1", jobID)
	}
	if gotAuth != "Bearer "+token {
		t.Errorf("Authorization = %q, want the bearer credential", gotAuth)
	}
	if bytes.Contains(gotBody, []byte(token)) {
		t.Errorf("request body carries the token: %s", gotBody)
	}
	for _, arg := range args {
		if strings.Contains(arg, token) {
			t.Errorf("job argument %q carries the token", arg)
		}
	}

	var submitted protocol.JobSubmitRequest
	if err := json.Unmarshal(gotBody, &submitted); err != nil {
		t.Fatalf("decode submit request: %v", err)
	}
	for _, arg := range submitted.Args {
		if strings.Contains(arg, token) {
			t.Errorf("submitted arg %q carries the token", arg)
		}
	}
	if submitted.OutputFilename != "out.mp4" {
		t.Errorf("submitted output filename = %q, want out.mp4", submitted.OutputFilename)
	}
}
