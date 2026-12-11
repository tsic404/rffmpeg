package client

import (
	"testing"
	"time"
)

// TestCalculateTransferTimeoutCoversFileSizedCompletion pins the budget the
// chunked upload's completion request uses. The server assembles (copies and
// hashes) the whole file before answering, so a > 100 MiB upload must not be
// bounded by the generic control-plane DefaultTimeout: doing so reports a
// failed upload after the server has already published the file.
func TestCalculateTransferTimeoutCoversFileSizedCompletion(t *testing.T) {
	tests := []struct {
		name string
		size int64
		want func(time.Duration) bool
	}{
		{"empty upload keeps the base budget", 0, func(d time.Duration) bool { return d == DefaultTimeout }},
		{"100 MiB completion outlives the control-plane timeout", LargeFileThreshold + 1, func(d time.Duration) bool { return d > DefaultTimeout }},
		{"budget is capped at UploadTimeout", 1 << 40, func(d time.Duration) bool { return d == UploadTimeout }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := calculateTransferTimeout(tt.size); !tt.want(got) {
				t.Fatalf("calculateTransferTimeout(%d) = %v, want predicate to hold (DefaultTimeout=%v, UploadTimeout=%v)",
					tt.size, got, DefaultTimeout, UploadTimeout)
			}
		})
	}
}
