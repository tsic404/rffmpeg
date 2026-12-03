package worker

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// TestAttemptNotifierRecordsEveryAttempt pins C-145: each launched process gets
// one start and one end record, numbered sequentially per claim, and the retry
// start is labelled as an encoding retry.
func TestAttemptNotifierRecordsEveryAttempt(t *testing.T) {
	var lines []string
	handler := func(chunk string) { lines = append(lines, strings.TrimSuffix(chunk, "\n")) }
	claimedAt := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	notifier := newAttemptNotifier("worker-1", &claimedAt, handler, nil)

	args := []string{"-vaapi_device", "/dev/dri/renderD128", "-i", "in.mp4", "-c:v", "h264_vaapi", "-f", "null", "-"}
	notifier.Start("initial", false, args)
	notifier.End("initial", ExecResult{ExitCode: 0})
	notifier.Fallback("h264_vaapi", "libx264")
	notifier.Start("initial", true, []string{"-i", "in.mp4", "-c:v", "libx264", "out.mp4"})
	notifier.End("initial", ExecResult{ExitCode: 1, Error: errors.New("bad\nframe=1")})

	if len(lines) != 5 {
		t.Fatalf("notifications = %v, want 5 lines", lines)
	}

	first := lines[0]
	for _, want := range []string{
		"attempt worker=worker-1",
		"claim=2026-12-03T10:00:00Z",
		"attempt=1",
		"event=start",
		"encoder=h264_vaapi",
		"device=/dev/dri/renderD128",
		"vaapi_device=/dev/dri/renderD128",
	} {
		if !strings.Contains(first, want) {
			t.Errorf("start line %q missing %q", first, want)
		}
	}
	if strings.Contains(first, "encoding_retry") {
		t.Errorf("initial attempt wrongly labelled a retry: %q", first)
	}
	if !strings.Contains(lines[1], "attempt=1") || !strings.Contains(lines[1], "event=end") ||
		!strings.Contains(lines[1], "result=success") {
		t.Errorf("end line = %q, want attempt 1 success", lines[1])
	}
	if lines[2] != "[rffmpeg] h264_vaapi unavailable, fallback to libx264" {
		t.Errorf("fallback line = %q", lines[2])
	}
	retryStart := lines[3]
	if !strings.Contains(retryStart, "attempt=2") || !strings.Contains(retryStart, "stage=encoding_retry") ||
		!strings.Contains(retryStart, "encoding_retry=true") {
		t.Errorf("retry start = %q, want attempt 2 marked as encoding retry", retryStart)
	}
	retryEnd := lines[4]
	if !strings.Contains(retryEnd, "attempt=2") || !strings.Contains(retryEnd, "result=failure") ||
		!strings.Contains(retryEnd, "bad") || strings.Contains(retryEnd, "frame=1") {
		t.Errorf("retry end = %q, want attempt 2 failure with a single-line reason", retryEnd)
	}
}
