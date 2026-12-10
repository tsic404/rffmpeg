package protocol

import (
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestMarshalUnmarshalJSON__roundTripsProtocolValue(t *testing.T) {
	created := time.Date(2024, 5, 6, 7, 8, 9, 0, time.UTC)
	in := JobInfo{
		ID:              "job-1",
		Status:          JobStatusRunning,
		InputFiles:      []string{"in.mkv"},
		Args:            []string{"-c:v", "copy"},
		OutputFilename:  "out.mkv",
		StreamingOutput: true,
		OutputFiles:     []string{"out.mkv"},
		WorkerID:        "worker-1",
		WorkerName:      "gpu-a",
		ExitCode:        -1,
		Retryable:       true,
		RetryCount:      2,
		CreatedAt:       created,
		UpdatedAt:       created.Add(time.Minute),
		ProgressPercent: 42.5,
	}

	raw, err := MarshalJSON(in)
	if err != nil {
		t.Fatalf("MarshalJSON() error = %v", err)
	}

	var got JobInfo
	if err := UnmarshalJSON(raw, &got); err != nil {
		t.Fatalf("UnmarshalJSON() error = %v", err)
	}
	if !reflect.DeepEqual(got, in) {
		t.Errorf("round-trip mismatch:\n got %+v\nwant %+v", got, in)
	}
}

func TestMarshalJSON__returnsErrorForUnsupportedValue(t *testing.T) {
	if _, err := MarshalJSON(make(chan int)); err == nil {
		t.Fatal("MarshalJSON(chan) returned nil error")
	}
}

func TestUnmarshalJSON__returnsErrorForInvalidDocument(t *testing.T) {
	var job JobInfo
	if err := UnmarshalJSON([]byte(`{"id":`), &job); err == nil {
		t.Fatal("UnmarshalJSON() accepted a truncated JSON document")
	}
}

func TestParseJobStatus__acceptsEveryDefinedStatus(t *testing.T) {
	statuses := []JobStatus{
		JobStatusPending,
		JobStatusQueued,
		JobStatusRunning,
		JobStatusCompleted,
		JobStatusFailed,
		JobStatusCancelled,
		JobStatusTimeout,
	}

	for _, status := range statuses {
		got, ok := ParseJobStatus(string(status))
		if !ok {
			t.Errorf("ParseJobStatus(%q) ok = false, want true", status)
		}
		if got != status {
			t.Errorf("ParseJobStatus(%q) = %q, want %q", status, got, status)
		}
	}
}

func TestParseJobStatus__rejectsUnknownStatus(t *testing.T) {
	got, ok := ParseJobStatus("archived")
	if ok {
		t.Errorf("ParseJobStatus(archived) ok = true, want false")
	}
	if got != "" {
		t.Errorf("ParseJobStatus(archived) = %q, want the zero value", got)
	}
}

func TestParseWorkerStatus__acceptsEveryDefinedStatus(t *testing.T) {
	statuses := []WorkerStatus{
		WorkerStatusIdle,
		WorkerStatusBusy,
		WorkerStatusOffline,
	}

	for _, status := range statuses {
		got, ok := ParseWorkerStatus(string(status))
		if !ok {
			t.Errorf("ParseWorkerStatus(%q) ok = false, want true", status)
		}
		if got != status {
			t.Errorf("ParseWorkerStatus(%q) = %q, want %q", status, got, status)
		}
	}
}

func TestParseWorkerStatus__rejectsUnknownStatus(t *testing.T) {
	got, ok := ParseWorkerStatus("degraded")
	if ok {
		t.Errorf("ParseWorkerStatus(degraded) ok = true, want false")
	}
	if got != "" {
		t.Errorf("ParseWorkerStatus(degraded) = %q, want the zero value", got)
	}
}

func TestIsTerminalStatus__truthTableOverAllJobStatuses(t *testing.T) {
	cases := map[JobStatus]bool{
		JobStatusPending:   false,
		JobStatusQueued:    false,
		JobStatusRunning:   false,
		JobStatusCompleted: true,
		JobStatusFailed:    true,
		JobStatusCancelled: true,
		JobStatusTimeout:   true,
	}

	for status, want := range cases {
		if got := IsTerminalStatus(status); got != want {
			t.Errorf("IsTerminalStatus(%q) = %v, want %v", status, got, want)
		}
	}
}

func TestIsErrorStatus__truthTableOverAllJobStatuses(t *testing.T) {
	cases := map[JobStatus]bool{
		JobStatusPending:   false,
		JobStatusQueued:    false,
		JobStatusRunning:   false,
		JobStatusCompleted: false,
		JobStatusFailed:    true,
		JobStatusCancelled: true,
		JobStatusTimeout:   true,
	}

	for status, want := range cases {
		if got := IsErrorStatus(status); got != want {
			t.Errorf("IsErrorStatus(%q) = %v, want %v", status, got, want)
		}
	}
}

func TestJobInfoDuration__zeroWithoutStartedAt(t *testing.T) {
	finished := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	job := JobInfo{FinishedAt: &finished}

	if got := job.Duration(); got != 0 {
		t.Errorf("Duration() = %v, want 0 without StartedAt", got)
	}
}

func TestJobInfoDuration__exactDifferenceWhenFinished(t *testing.T) {
	started := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	finished := started.Add(90 * time.Second)
	job := JobInfo{StartedAt: &started, FinishedAt: &finished}

	if got := job.Duration(); got != 90*time.Second {
		t.Errorf("Duration() = %v, want 1m30s", got)
	}
}

func TestJobInfoDuration__positiveElapsedWhileRunning(t *testing.T) {
	started := time.Now().Add(-time.Hour)
	job := JobInfo{StartedAt: &started}

	got := job.Duration()
	if got < 50*time.Minute || got > 2*time.Hour {
		t.Errorf("Duration() = %v, want the elapsed time since StartedAt", got)
	}
}

func TestWorkerCapabilitiesHasEncoder__presentAbsentAndEmpty(t *testing.T) {
	caps := WorkerCapabilities{Encoders: []string{"libx264", "h264_nvenc"}}

	if !caps.HasEncoder("h264_nvenc") {
		t.Error("HasEncoder(h264_nvenc) = false, want true for a listed encoder")
	}
	if caps.HasEncoder("hevc_nvenc") {
		t.Error("HasEncoder(hevc_nvenc) = true, want false for an unlisted encoder")
	}
	if caps.HasEncoder("") {
		t.Error("HasEncoder(\"\") = true, want false")
	}
	emptyCaps := WorkerCapabilities{}
	if emptyCaps.HasEncoder("libx264") {
		t.Error("HasEncoder with an empty list = true, want false")
	}
}

func TestWorkerCapabilitiesHasDecoder__presentAbsentAndEmpty(t *testing.T) {
	caps := WorkerCapabilities{Decoders: []string{"h264", "hevc"}}

	if !caps.HasDecoder("hevc") {
		t.Error("HasDecoder(hevc) = false, want true for a listed decoder")
	}
	if caps.HasDecoder("av1") {
		t.Error("HasDecoder(av1) = true, want false for an unlisted decoder")
	}
	if caps.HasDecoder("") {
		t.Error("HasDecoder(\"\") = true, want false")
	}
	emptyCaps := WorkerCapabilities{}
	if emptyCaps.HasDecoder("h264") {
		t.Error("HasDecoder with an empty list = true, want false")
	}
}

func TestNewWSMessage__setsTypeJobIDAndTimestamp(t *testing.T) {
	before := time.Now()
	msg := NewWSMessage(WSMsgStdout, "job-42")
	after := time.Now()

	if msg.Type != WSMsgStdout {
		t.Errorf("Type = %q, want %q", msg.Type, WSMsgStdout)
	}
	if msg.JobID != "job-42" {
		t.Errorf("JobID = %q, want job-42", msg.JobID)
	}
	if msg.Payload != "" || msg.Data != nil {
		t.Errorf("Payload/Data = %q/%v, want both unset", msg.Payload, msg.Data)
	}
	if msg.Timestamp.Before(before) || msg.Timestamp.After(after) {
		t.Errorf("Timestamp = %v, want it between %v and %v", msg.Timestamp, before, after)
	}
}

func TestNewHeartbeatMessage__setsHeartbeatTypeAndTimestamp(t *testing.T) {
	before := time.Now()
	msg := NewHeartbeatMessage()
	after := time.Now()

	if msg.Type != WSMsgHeartbeat {
		t.Errorf("Type = %q, want %q", msg.Type, WSMsgHeartbeat)
	}
	if msg.JobID != "" {
		t.Errorf("JobID = %q, want empty on a heartbeat", msg.JobID)
	}
	if msg.Payload != "" || msg.Data != nil {
		t.Errorf("Payload/Data = %q/%v, want both unset", msg.Payload, msg.Data)
	}
	if msg.Timestamp.Before(before) || msg.Timestamp.After(after) {
		t.Errorf("Timestamp = %v, want it between %v and %v", msg.Timestamp, before, after)
	}
}

func TestProtocolErrorMessage__includesDetailOnlyWhenPresent(t *testing.T) {
	plain := NewProtocolError(ErrCodeInvalidRequest, "bad input", errors.New("cause"))
	if got, want := plain.Error(), "invalid_request: bad input"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}

	detailed := NewProtocolErrorWithDetail(ErrCodeNotFound, "missing", "job 7", nil)
	if got, want := detailed.Error(), "not_found: missing (job 7)"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
}

func TestProtocolErrorUnwrap__returnsWrappedCause(t *testing.T) {
	cause := errors.New("driver failure")
	err := NewProtocolError(ErrCodeInternalError, "probe failed", cause)

	if !errors.Is(err, cause) {
		t.Errorf("Unwrap() = %v, want the wrapped cause", err.Unwrap())
	}
}

func TestProtocolErrorToResponse__copiesCodeMessageAndDetail(t *testing.T) {
	err := NewProtocolErrorWithDetail(ErrCodeConflict, "exists", "id 9", nil)

	resp := err.ToResponse()
	if resp.Code != ErrCodeConflict || resp.Message != "exists" || resp.Detail != "id 9" {
		t.Errorf("ToResponse() = %+v, want conflict/exists/id 9", resp)
	}
}

func TestStdoutChunkBase64__roundTripsArbitraryBytes(t *testing.T) {
	data := []byte{0x00, 0xff, 0xfe, 0x80, 'a', '\n'}

	encoded := EncodeStdoutChunk(data)
	decoded, err := StdoutChunkBase64(encoded)
	if err != nil {
		t.Fatalf("StdoutChunkBase64() error = %v", err)
	}
	if !reflect.DeepEqual(decoded, data) {
		t.Errorf("decoded = %v, want %v byte-for-byte", decoded, data)
	}
}

func TestStdoutChunkBase64__returnsErrorForInvalidBase64(t *testing.T) {
	if _, err := StdoutChunkBase64("not*base64"); err == nil {
		t.Fatal("StdoutChunkBase64() accepted an invalid encoding")
	}
}

func TestFailureTypeIsValid__acceptsEveryClassification(t *testing.T) {
	valid := []FailureType{
		FailureInputUnreachable,
		FailureEncoderUnsupported,
		FailureEncoderUnavailable,
		FailureDiskFull,
		FailureTimeout,
		FailureWorkerCrash,
		FailureFFmpegError,
		FailureNoWorkerAvailable,
		FailureInfra,
	}
	for _, failure := range valid {
		if !failure.IsValid() {
			t.Errorf("IsValid(%q) = false, want true", failure)
		}
	}
	if FailureType("RANDOM").IsValid() {
		t.Error("IsValid(RANDOM) = true, want false")
	}
	if FailureType("").IsValid() {
		t.Error("IsValid(\"\") = true, want false")
	}
}

func TestFailureTypeRetryable__onlyTimeoutAndWorkerCrash(t *testing.T) {
	retryable := []FailureType{FailureTimeout, FailureWorkerCrash}
	for _, failure := range retryable {
		if !failure.Retryable() {
			t.Errorf("Retryable(%q) = false, want true", failure)
		}
	}

	notRetryable := []FailureType{
		FailureInputUnreachable,
		FailureEncoderUnsupported,
		FailureEncoderUnavailable,
		FailureDiskFull,
		FailureFFmpegError,
		FailureNoWorkerAvailable,
		FailureInfra,
		FailureType(""),
	}
	for _, failure := range notRetryable {
		if failure.Retryable() {
			t.Errorf("Retryable(%q) = true, want false", failure)
		}
	}
}

func TestNewStderrMessage__setsStderrTypeJobIDAndChunk(t *testing.T) {
	msg := NewStderrMessage("job-1", "boom\n")

	if msg.Type != WSMsgStderr || msg.JobID != "job-1" || msg.Payload != "boom\n" {
		t.Errorf("NewStderrMessage() = %+v, want stderr/job-1/boom", msg)
	}
	if msg.Timestamp.IsZero() {
		t.Error("Timestamp is zero, want the construction time")
	}
}

func TestNewStdoutMessage__setsStdoutTypeJobIDAndChunk(t *testing.T) {
	msg := NewStdoutMessage("job-2", "frame\n")

	if msg.Type != WSMsgStdout || msg.JobID != "job-2" || msg.Payload != "frame\n" {
		t.Errorf("NewStdoutMessage() = %+v, want stdout/job-2/frame", msg)
	}
	if msg.Timestamp.IsZero() {
		t.Error("Timestamp is zero, want the construction time")
	}
}

func TestNewStatusMessage__carriesStatusPayload(t *testing.T) {
	msg := NewStatusMessage("job-3", JobStatusRunning, 0, "warming up")

	if msg.Type != WSMsgStatus || msg.JobID != "job-3" {
		t.Errorf("Type/JobID = %q/%q, want status/job-3", msg.Type, msg.JobID)
	}
	payload, ok := msg.Data.(WSStatusPayload)
	if !ok {
		t.Fatalf("Data = %T, want WSStatusPayload", msg.Data)
	}
	if payload.Status != JobStatusRunning || payload.ExitCode != 0 || payload.Error != "warming up" {
		t.Errorf("payload = %+v, want running/0/warming up", payload)
	}
}

func TestNewProgressMessage__carriesProgressPayload(t *testing.T) {
	msg := NewProgressMessage("job-4", 37.5, 12, 80, 1.25, 3)

	if msg.Type != WSMsgProgress || msg.JobID != "job-4" {
		t.Errorf("Type/JobID = %q/%q, want progress/job-4", msg.Type, msg.JobID)
	}
	payload, ok := msg.Data.(WSProgressPayload)
	if !ok {
		t.Fatalf("Data = %T, want WSProgressPayload", msg.Data)
	}
	want := WSProgressPayload{
		Percent:    37.5,
		TimeUs:     12,
		DurationUs: 80,
		Speed:      1.25,
		EtaSeconds: 3,
	}
	if !reflect.DeepEqual(payload, want) {
		t.Errorf("payload = %+v, want %+v", payload, want)
	}
}

func TestNewCompleteMessage__reportsCompletedStatusAndExitCode(t *testing.T) {
	msg := NewCompleteMessage("job-5", 0)

	if msg.Type != WSMsgComplete || msg.JobID != "job-5" {
		t.Errorf("Type/JobID = %q/%q, want complete/job-5", msg.Type, msg.JobID)
	}
	payload, ok := msg.Data.(WSStatusPayload)
	if !ok {
		t.Fatalf("Data = %T, want WSStatusPayload", msg.Data)
	}
	if payload.Status != JobStatusCompleted || payload.ExitCode != 0 {
		t.Errorf("payload = %+v, want completed/0", payload)
	}
}

func TestNewErrorMessage__setsErrorTypeAndPayload(t *testing.T) {
	msg := NewErrorMessage("job-6", "ffmpeg exited 1")

	if msg.Type != WSMsgError || msg.JobID != "job-6" || msg.Payload != "ffmpeg exited 1" {
		t.Errorf("NewErrorMessage() = %+v, want error/job-6/message", msg)
	}
	if msg.Timestamp.IsZero() {
		t.Error("Timestamp is zero, want the construction time")
	}
}
