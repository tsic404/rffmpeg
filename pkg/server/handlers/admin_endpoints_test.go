package handlers_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/tsic404/rffmpeg/pkg/protocol"
	"github.com/tsic404/rffmpeg/pkg/server/handlers"
	"github.com/tsic404/rffmpeg/pkg/server/ratelimit"
)

// newAdminTestHandler reuses the package harness for the database-backed
// Handler and layers the runtime rate limit config the admin endpoints mutate.
func newAdminTestHandler(t *testing.T, cfg *ratelimit.RuntimeConfig) (*handlers.AdminHandler, *handlers.Handler, func()) {
	t.Helper()
	h, _, cleanup := setupTest(t)
	return handlers.NewAdminHandler(h, cfg), h, cleanup
}

// serveAdminRequest invokes an admin handler directly; none of them read path
// or auth state, only the body.
func serveAdminRequest(t *testing.T, endpoint http.HandlerFunc, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, target, nil)
	} else {
		req = httptest.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	endpoint(rec, req)
	return rec
}

// decodeAdminConfig proves the response carries exactly the two documented
// runtime-config keys and returns their values.
func decodeAdminConfig(t *testing.T, rec *httptest.ResponseRecorder) (enabled bool, limit int) {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	keys := make([]string, 0, len(body))
	for key := range body {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	wantKeys := []string{"max_concurrent_jobs_per_client", "rate_limit_enabled"}
	if !slices.Equal(keys, wantKeys) {
		t.Errorf("config keys = %v, want %v", keys, wantKeys)
	}
	if err := json.Unmarshal(body["rate_limit_enabled"], &enabled); err != nil {
		t.Fatalf("decode rate_limit_enabled: %v", err)
	}
	if err := json.Unmarshal(body["max_concurrent_jobs_per_client"], &limit); err != nil {
		t.Fatalf("decode max_concurrent_jobs_per_client: %v", err)
	}
	return enabled, limit
}

func TestAdminGetConfig__ReturnsCurrentRateLimitSettings(t *testing.T) {
	cfg := &ratelimit.RuntimeConfig{Enabled: true, Limit: 4}
	admin, _, cleanup := newAdminTestHandler(t, cfg)
	defer cleanup()

	rec := serveAdminRequest(t, admin.GetConfig, "GET", "/admin/config", "")
	enabled, limit := decodeAdminConfig(t, rec)

	if !enabled {
		t.Errorf("rate_limit_enabled = false, want true")
	}
	if limit != 4 {
		t.Errorf("max_concurrent_jobs_per_client = %d, want 4", limit)
	}
}

// TestAdminUpdateConfig__PatchTakesEffectAndLaterGetReturnsIt pins the
// mutation contract: a PATCH response carries the new knobs, the patch lands in
// the shared RuntimeConfig, and a subsequent GET on the same handler returns
// those values. The GET reads the same in-memory config the PATCH wrote, so this
// observes handler-visible state, not storage durability.
func TestAdminUpdateConfig__PatchTakesEffectAndLaterGetReturnsIt(t *testing.T) {
	cfg := &ratelimit.RuntimeConfig{Enabled: false, Limit: 2}
	admin, _, cleanup := newAdminTestHandler(t, cfg)
	defer cleanup()

	rec := serveAdminRequest(t, admin.UpdateConfig, "PATCH", "/admin/config",
		`{"rate_limit_enabled":true,"max_concurrent_jobs_per_client":6}`)
	enabled, limit := decodeAdminConfig(t, rec)

	if !enabled {
		t.Errorf("patch response rate_limit_enabled = false, want true")
	}
	if limit != 6 {
		t.Errorf("patch response max_concurrent_jobs_per_client = %d, want 6", limit)
	}
	// The patch must land in the shared runtime config, not just the response.
	if !cfg.IsEnabled() {
		t.Errorf("runtime config Enabled = false after patch, want true")
	}
	if got := cfg.GetLimit(); got != 6 {
		t.Errorf("runtime config Limit = %d after patch, want 6", got)
	}

	// A later GET on this handler reads back the values the patch applied.
	laterRec := serveAdminRequest(t, admin.GetConfig, "GET", "/admin/config", "")
	laterEnabled, laterLimit := decodeAdminConfig(t, laterRec)
	if !laterEnabled || laterLimit != 6 {
		t.Errorf("GetConfig after patch = (%t, %d), want (true, 6)", laterEnabled, laterLimit)
	}
}

func TestAdminUpdateConfigInvalidJSON__ReturnsInvalidRequestEnvelope(t *testing.T) {
	cfg := &ratelimit.RuntimeConfig{Enabled: false, Limit: 2}
	admin, _, cleanup := newAdminTestHandler(t, cfg)
	defer cleanup()

	rec := serveAdminRequest(t, admin.UpdateConfig, "PATCH", "/admin/config", `{`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (body %q)", rec.Code, rec.Body.String())
	}
	var resp protocol.ErrorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode error response %q: %v", rec.Body.String(), err)
	}
	if resp.Code != protocol.ErrCodeInvalidRequest {
		t.Errorf("code = %q, want %q", resp.Code, protocol.ErrCodeInvalidRequest)
	}
	if resp.Message != "Invalid JSON body" {
		t.Errorf("message = %q, want %q", resp.Message, "Invalid JSON body")
	}
	// A rejected body must not partially apply: both knobs stay as they were.
	if cfg.IsEnabled() || cfg.GetLimit() != 2 {
		t.Errorf("runtime config changed to (%t, %d) after invalid JSON", cfg.IsEnabled(), cfg.GetLimit())
	}
}

func TestAdminUpdateConfigNonPositiveLimit__KeepsCurrentLimit(t *testing.T) {
	for _, value := range []string{"0", "-3"} {
		cfg := &ratelimit.RuntimeConfig{Enabled: true, Limit: 5}
		admin, _, cleanup := newAdminTestHandler(t, cfg)

		rec := serveAdminRequest(t, admin.UpdateConfig, "PATCH", "/admin/config",
			`{"max_concurrent_jobs_per_client":`+value+`}`)
		enabled, limit := decodeAdminConfig(t, rec)

		if !enabled {
			t.Errorf("rate_limit_enabled = false, want true (limit %s)", value)
		}
		if limit != 5 || cfg.GetLimit() != 5 {
			t.Errorf("max_concurrent_jobs_per_client = %d/%d, want 5 kept (patch %s)",
				limit, cfg.GetLimit(), value)
		}
		cleanup()
	}
}

func TestAdminUpdateConfigUnknownField__IgnoresItAndAppliesKnownField(t *testing.T) {
	cfg := &ratelimit.RuntimeConfig{Enabled: true, Limit: 3}
	admin, _, cleanup := newAdminTestHandler(t, cfg)
	defer cleanup()

	rec := serveAdminRequest(t, admin.UpdateConfig, "PATCH", "/admin/config",
		`{"max_concurrent_jobs_per_client":9,"not_a_patchable_knob":true}`)
	enabled, limit := decodeAdminConfig(t, rec)

	if !enabled {
		t.Errorf("rate_limit_enabled = false, want true (unchanged)")
	}
	if limit != 9 {
		t.Errorf("max_concurrent_jobs_per_client = %d, want 9", limit)
	}
}

func TestAdminGetMetrics__ReportsActiveAndRejectedCounts(t *testing.T) {
	admin, h, cleanup := newAdminTestHandler(t, &ratelimit.RuntimeConfig{Enabled: true, Limit: 2})
	defer cleanup()

	counter := ratelimit.NewInMemoryCounter()
	for range 2 {
		if _, ok := counter.TryIncrement("client-a", 2); !ok {
			t.Fatalf("client-a increment rejected below its limit")
		}
	}
	// Third concurrent submission from client-a is over its limit and counted.
	if _, ok := counter.TryIncrement("client-a", 2); ok {
		t.Fatalf("client-a increment above its limit was accepted")
	}
	if _, ok := counter.TryIncrement("client-b", 2); !ok {
		t.Fatalf("client-b increment rejected below its limit")
	}
	h.SetRateLimiter(counter)

	rec := serveAdminRequest(t, admin.GetMetrics, "GET", "/admin/metrics", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	keys := make([]string, 0, len(body))
	for key := range body {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	if want := []string{"rejected_count", "total_active_jobs"}; !slices.Equal(keys, want) {
		t.Errorf("metrics keys = %v, want %v", keys, want)
	}
	var metrics struct {
		TotalActiveJobs int   `json:"total_active_jobs"`
		RejectedCount   int64 `json:"rejected_count"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &metrics); err != nil {
		t.Fatalf("decode metrics %q: %v", rec.Body.String(), err)
	}
	if metrics.TotalActiveJobs != 3 {
		t.Errorf("total_active_jobs = %d, want 3", metrics.TotalActiveJobs)
	}
	if metrics.RejectedCount != 1 {
		t.Errorf("rejected_count = %d, want 1", metrics.RejectedCount)
	}
}
