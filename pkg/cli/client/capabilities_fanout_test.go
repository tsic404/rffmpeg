package client_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/tsic404/rffmpeg/pkg/cli/client"
	"github.com/tsic404/rffmpeg/pkg/protocol"
)

// fanoutServer answers one path with one canned body and status.
type fanoutServer struct {
	status int
	body   string
}

func newFanoutServer(t *testing.T, routes map[string]fanoutServer) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp, ok := routes[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(resp.status)
		_, _ = w.Write([]byte(resp.body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func assertUniqueSorted(t *testing.T, values []string) {
	t.Helper()
	if !sort.StringsAreSorted(values) {
		t.Errorf("values are not sorted: %v", values)
	}
	seen := make(map[string]bool, len(values))
	for _, v := range values {
		if seen[v] {
			t.Errorf("value %q appears more than once in %v", v, values)
		}
		seen[v] = true
	}
}

// TestListAllCapabilities__returnsDeduplicatedSortedServerAggregate pins that
// every capability query returns the server's aggregated, deduplicated and
// sorted union across workers as-is: no duplicate values survive and the order
// the server chose is preserved.
func TestListAllCapabilities__returnsDeduplicatedSortedServerAggregate(t *testing.T) {
	encoderBody := `{"encoders":[{"name":"aac","description":"AAC","type":"audio"},{"name":"libx264","description":"H.264","type":"video"},{"name":"libx265","description":"H.265","type":"video"}]}`
	decoderBody := `{"decoders":[{"name":"aac","description":"AAC","type":"audio"},{"name":"h264","description":"H.264","type":"video"}]}`
	filtersBody := "Filters:\naformat\nscale\n"
	pixFmtsBody := "Pixel formats:\nyuv420p\nyuv444p\n"
	formatsBody := "File formats:\nmatroska\nmp4\n"

	srv := newFanoutServer(t, map[string]fanoutServer{
		"/api/v1/encoders": {http.StatusOK, encoderBody},
		"/api/v1/decoders": {http.StatusOK, decoderBody},
		"/api/v1/hwaccels": {http.StatusOK, "cuda\nqsv\nvaapi\n"},
		"/api/v1/filters":  {http.StatusOK, filtersBody},
		"/api/v1/pix_fmts": {http.StatusOK, pixFmtsBody},
		"/api/v1/formats":  {http.StatusOK, formatsBody},
	})
	c := client.New(srv.URL, "")

	t.Run("encoders", func(t *testing.T) {
		got, err := c.ListAllEncoders()
		if err != nil {
			t.Fatalf("ListAllEncoders: %v", err)
		}
		want := []protocol.EncoderInfo{
			{Name: "aac", Description: "AAC", Type: "audio"},
			{Name: "libx264", Description: "H.264", Type: "video"},
			{Name: "libx265", Description: "H.265", Type: "video"},
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("encoders = %#v, want %#v", got, want)
		}
		names := make([]string, len(got))
		for i, e := range got {
			names[i] = e.Name
		}
		assertUniqueSorted(t, names)
	})

	t.Run("decoders", func(t *testing.T) {
		got, err := c.ListAllDecoders()
		if err != nil {
			t.Fatalf("ListAllDecoders: %v", err)
		}
		want := []protocol.DecoderInfo{
			{Name: "aac", Description: "AAC", Type: "audio"},
			{Name: "h264", Description: "H.264", Type: "video"},
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("decoders = %#v, want %#v", got, want)
		}
		names := make([]string, len(got))
		for i, d := range got {
			names[i] = d.Name
		}
		assertUniqueSorted(t, names)
	})

	stringsCases := []struct {
		name string
		call func() ([]string, error)
		want []string
	}{
		{"hwaccels", c.ListAllHwaccels, []string{"cuda", "qsv", "vaapi"}},
		{"filters", func() ([]string, error) { return c.ListAllFilters(false) }, []string{"aformat", "scale"}},
		{"pix_fmts", func() ([]string, error) { return c.ListAllPixFmts(false) }, []string{"yuv420p", "yuv444p"}},
		{"formats", func() ([]string, error) { return c.ListAllFormats(false) }, []string{"matroska", "mp4"}},
	}
	for _, tc := range stringsCases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.call()
			if err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("%s = %v, want %v", tc.name, got, tc.want)
			}
			assertUniqueSorted(t, got)
		})
	}
}

// TestListAllCapabilities__JSONModeReturnsItems pins the documented ?json=1
// branch: the structured "items" array is decoded and returned unchanged.
func TestListAllCapabilities__JSONModeReturnsItems(t *testing.T) {
	srv := newFanoutServer(t, map[string]fanoutServer{
		"/api/v1/filters":  {http.StatusOK, `{"items":["aformat","scale"]}`},
		"/api/v1/pix_fmts": {http.StatusOK, `{"items":["yuv420p","yuv444p"]}`},
		"/api/v1/formats":  {http.StatusOK, `{"items":["matroska","mp4"]}`},
	})
	c := client.New(srv.URL, "")

	cases := []struct {
		name string
		call func() ([]string, error)
		want []string
	}{
		{"filters", func() ([]string, error) { return c.ListAllFilters(true) }, []string{"aformat", "scale"}},
		{"pix_fmts", func() ([]string, error) { return c.ListAllPixFmts(true) }, []string{"yuv420p", "yuv444p"}},
		{"formats", func() ([]string, error) { return c.ListAllFormats(true) }, []string{"matroska", "mp4"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.call()
			if err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("%s = %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}

// TestListAllCapabilities__nonOKReturnsWrappedClientError pins the error path:
// a non-200 answer carrying a server message becomes the documented
// "<query> failed: <message>" client error instead of a bare status.
func TestListAllCapabilities__nonOKReturnsWrappedClientError(t *testing.T) {
	const body = `{"code":"busy","message":"cluster busy"}`
	srv := newFanoutServer(t, map[string]fanoutServer{
		"/api/v1/encoders": {http.StatusServiceUnavailable, body},
		"/api/v1/decoders": {http.StatusServiceUnavailable, body},
		"/api/v1/hwaccels": {http.StatusServiceUnavailable, body},
		"/api/v1/filters":  {http.StatusServiceUnavailable, body},
		"/api/v1/pix_fmts": {http.StatusServiceUnavailable, body},
		"/api/v1/formats":  {http.StatusServiceUnavailable, body},
	})
	c := client.New(srv.URL, "")

	cases := []struct {
		name string
		call func() error
		want string
	}{
		{"encoders", func() error { _, err := c.ListAllEncoders(); return err }, "list encoders failed: cluster busy"},
		{"decoders", func() error { _, err := c.ListAllDecoders(); return err }, "list decoders failed: cluster busy"},
		{"hwaccels", func() error { _, err := c.ListAllHwaccels(); return err }, "list hwaccels failed: cluster busy"},
		{"filters", func() error { _, err := c.ListAllFilters(false); return err }, "list filters failed: cluster busy"},
		{"pix_fmts", func() error { _, err := c.ListAllPixFmts(false); return err }, "list pix_fmts failed: cluster busy"},
		{"formats", func() error { _, err := c.ListAllFormats(false); return err }, "list formats failed: cluster busy"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call()
			if err == nil {
				t.Fatal("expected an error, got nil")
			}
			if err.Error() != tc.want {
				t.Errorf("error = %q, want %q", err, tc.want)
			}
		})
	}
}

// TestListAllCapabilities__malformedJSONReturnsDecodeError pins the other error
// path: a 200 with a body that is not the documented JSON document surfaces the
// wrapped decode error.
func TestListAllCapabilities__malformedJSONReturnsDecodeError(t *testing.T) {
	srv := newFanoutServer(t, map[string]fanoutServer{
		"/api/v1/encoders": {http.StatusOK, "{"},
		"/api/v1/decoders": {http.StatusOK, "{"},
		"/api/v1/filters":  {http.StatusOK, "{"},
		"/api/v1/pix_fmts": {http.StatusOK, "{"},
		"/api/v1/formats":  {http.StatusOK, "{"},
	})
	c := client.New(srv.URL, "")

	cases := []struct {
		name string
		call func() error
	}{
		{"encoders", func() error { _, err := c.ListAllEncoders(); return err }},
		{"decoders", func() error { _, err := c.ListAllDecoders(); return err }},
		{"filters_json", func() error { _, err := c.ListAllFilters(true); return err }},
		{"pix_fmts_json", func() error { _, err := c.ListAllPixFmts(true); return err }},
		{"formats_json", func() error { _, err := c.ListAllFormats(true); return err }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call()
			if err == nil {
				t.Fatal("expected a decode error, got nil")
			}
			if !strings.HasPrefix(err.Error(), "failed to decode response: ") {
				t.Errorf("error = %q, want the wrapped decode error", err)
			}
		})
	}
}

// TestListAllCapabilities__emptyAggregateReturnsEmptySlice pins the empty-cluster
// answer: every query reports an empty slice, never nil, so callers can range
// over the result without a nil check.
func TestListAllCapabilities__emptyAggregateReturnsEmptySlice(t *testing.T) {
	srv := newFanoutServer(t, map[string]fanoutServer{
		"/api/v1/encoders": {http.StatusOK, `{"encoders":[]}`},
		"/api/v1/decoders": {http.StatusOK, `{"decoders":[]}`},
		"/api/v1/hwaccels": {http.StatusOK, ""},
		"/api/v1/filters":  {http.StatusOK, ""},
		"/api/v1/pix_fmts": {http.StatusOK, ""},
		"/api/v1/formats":  {http.StatusOK, ""},
	})
	c := client.New(srv.URL, "")

	itemsCases := []struct {
		name string
		call func() ([]string, error)
	}{
		{"hwaccels", c.ListAllHwaccels},
		{"filters", func() ([]string, error) { return c.ListAllFilters(false) }},
		{"pix_fmts", func() ([]string, error) { return c.ListAllPixFmts(false) }},
		{"formats", func() ([]string, error) { return c.ListAllFormats(false) }},
	}
	for _, tc := range itemsCases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.call()
			if err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			if got == nil {
				t.Fatalf("%s returned nil, want an empty slice", tc.name)
			}
			if len(got) != 0 {
				t.Errorf("%s = %v, want empty", tc.name, got)
			}
		})
	}

	t.Run("encoders", func(t *testing.T) {
		got, err := c.ListAllEncoders()
		if err != nil {
			t.Fatalf("ListAllEncoders: %v", err)
		}
		if got == nil || len(got) != 0 {
			t.Errorf("ListAllEncoders = %#v, want an empty non-nil slice", got)
		}
	})

	t.Run("decoders", func(t *testing.T) {
		got, err := c.ListAllDecoders()
		if err != nil {
			t.Fatalf("ListAllDecoders: %v", err)
		}
		if got == nil || len(got) != 0 {
			t.Errorf("ListAllDecoders = %#v, want an empty non-nil slice", got)
		}
	})
}

// TestListWorkersByEncoder__returnsOnlyWorkersAdvertisingEncoder pins the lookup
// result: the workers the server reports for the requested encoder, no others.
func TestListWorkersByEncoder__returnsOnlyWorkersAdvertisingEncoder(t *testing.T) {
	const body = `{"encoder":"libx264","workers":[{"id":"w-1","status":"online","encoders":["libx264"]},{"id":"w-2","status":"online","encoders":["libx264","libx265"]}]}`
	srv := newFanoutServer(t, map[string]fanoutServer{
		"/api/v1/encoders/libx264/workers": {http.StatusOK, body},
	})
	c := client.New(srv.URL, "")

	got, err := c.ListWorkersByEncoder("libx264")
	if err != nil {
		t.Fatalf("ListWorkersByEncoder: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("workers = %#v, want 2", got)
	}
	if got[0].ID != "w-1" || got[1].ID != "w-2" {
		t.Errorf("worker IDs = %q, %q, want w-1, w-2", got[0].ID, got[1].ID)
	}
	for _, w := range got {
		found := false
		for _, enc := range w.Encoders {
			if enc == "libx264" {
				found = true
			}
		}
		if !found {
			t.Errorf("worker %q does not advertise libx264", w.ID)
		}
	}
}

// TestListWorkersByEncoder__unknownEncoderReturnsEmptyWithoutError pins the
// miss: an encoder no worker advertises is an empty answer, not an error.
func TestListWorkersByEncoder__unknownEncoderReturnsEmptyWithoutError(t *testing.T) {
	srv := newFanoutServer(t, map[string]fanoutServer{
		"/api/v1/encoders/no_such_encoder/workers": {http.StatusOK, `{"encoder":"no_such_encoder","workers":[]}`},
	})
	c := client.New(srv.URL, "")

	got, err := c.ListWorkersByEncoder("no_such_encoder")
	if err != nil {
		t.Fatalf("ListWorkersByEncoder: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("workers = %#v, want none", got)
	}
}

// TestGetWorker__returnsWorkerPayloadOn200 pins the success shape: the worker
// object nested under "worker" is unwrapped and returned.
func TestGetWorker__returnsWorkerPayloadOn200(t *testing.T) {
	body, _ := json.Marshal(map[string]client.WorkerInfo{
		"worker": {ID: "w-1", Name: "gpu-box", Status: "online", Encoders: []string{"libx264"}},
	})
	srv := newFanoutServer(t, map[string]fanoutServer{
		"/api/v1/workers/w-1": {http.StatusOK, string(body)},
	})
	c := client.New(srv.URL, "")

	got, err := c.GetWorker("w-1")
	if err != nil {
		t.Fatalf("GetWorker: %v", err)
	}
	if got == nil {
		t.Fatal("GetWorker returned nil worker")
	}
	if got.ID != "w-1" || got.Name != "gpu-box" {
		t.Errorf("worker = %#v, want id w-1 name gpu-box", got)
	}
	if !reflect.DeepEqual(got.Encoders, []string{"libx264"}) {
		t.Errorf("encoders = %v, want [libx264]", got.Encoders)
	}
}

// TestGetWorker__maps404ToWorkerNotFound pins the documented not-found error.
func TestGetWorker__maps404ToWorkerNotFound(t *testing.T) {
	srv := newFanoutServer(t, map[string]fanoutServer{})
	c := client.New(srv.URL, "")

	got, err := c.GetWorker("missing")
	if err == nil {
		t.Fatal("expected an error for a 404 worker lookup, got nil")
	}
	if got != nil {
		t.Errorf("worker = %#v, want nil on not found", got)
	}
	const want = "worker not found: missing"
	if err.Error() != want {
		t.Errorf("error = %q, want %q", err, want)
	}
}

// TestCapabilityRequests__networkFailureReturnsRequestFailed pins the transport
// error path: with the server gone every capability query reports its own
// "<query> request failed" error instead of an empty list.
func TestCapabilityRequests__networkFailureReturnsRequestFailed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := srv.URL
	srv.Close()
	c := client.New(url, "")

	cases := []struct {
		name string
		call func() error
		want string
	}{
		{"ListWorkers", func() error { _, err := c.ListWorkers(); return err }, "list workers request failed"},
		{"GetWorker", func() error { _, err := c.GetWorker("w-1"); return err }, "get worker request failed"},
		{"ListAllEncoders", func() error { _, err := c.ListAllEncoders(); return err }, "list encoders request failed"},
		{"ListAllDecoders", func() error { _, err := c.ListAllDecoders(); return err }, "list decoders request failed"},
		{"ListAllHwaccels", func() error { _, err := c.ListAllHwaccels(); return err }, "list hwaccels request failed"},
		{"ListAllFilters", func() error { _, err := c.ListAllFilters(false); return err }, "list filters request failed"},
		{"ListAllPixFmts", func() error { _, err := c.ListAllPixFmts(false); return err }, "list pix_fmts request failed"},
		{"ListAllFormats", func() error { _, err := c.ListAllFormats(false); return err }, "list formats request failed"},
		{"ListWorkersByEncoder", func() error { _, err := c.ListWorkersByEncoder("libx264"); return err }, "list workers by encoder request failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call()
			if err == nil {
				t.Fatal("expected a transport error, got nil")
			}
			if !strings.HasPrefix(err.Error(), tc.want+": ") {
				t.Errorf("error = %q, want prefix %q", err, tc.want)
			}
		})
	}
}

// TestCapabilityRequests__unbuildableURLReturnsCreateRequestError pins the
// request-construction path: a configured server URL the HTTP client cannot
// parse is reported as a request-creation error, not as a network failure.
func TestCapabilityRequests__unbuildableURLReturnsCreateRequestError(t *testing.T) {
	c := client.New("http://example.com/\x01", "")

	cases := []struct {
		name string
		call func() error
	}{
		{"ListWorkers", func() error { _, err := c.ListWorkers(); return err }},
		{"GetWorker", func() error { _, err := c.GetWorker("w-1"); return err }},
		{"ListAllEncoders", func() error { _, err := c.ListAllEncoders(); return err }},
		{"ListAllDecoders", func() error { _, err := c.ListAllDecoders(); return err }},
		{"ListAllHwaccels", func() error { _, err := c.ListAllHwaccels(); return err }},
		{"ListAllFilters", func() error { _, err := c.ListAllFilters(false); return err }},
		{"ListAllPixFmts", func() error { _, err := c.ListAllPixFmts(false); return err }},
		{"ListAllFormats", func() error { _, err := c.ListAllFormats(false); return err }},
		{"ListWorkersByEncoder", func() error { _, err := c.ListWorkersByEncoder("libx264"); return err }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call()
			if err == nil {
				t.Fatal("expected a request-creation error, got nil")
			}
			if !strings.HasPrefix(err.Error(), "failed to create request: ") {
				t.Errorf("error = %q, want the request-creation error", err)
			}
		})
	}
}

// TestListWorkers__returnsWorkersAndMapsServerErrors pins the list endpoint's
// success payload plus its server-message, bare-status and malformed-body
// error paths.
func TestListWorkers__returnsWorkersAndMapsServerErrors(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		srv := newFanoutServer(t, map[string]fanoutServer{
			"/api/v1/workers": {http.StatusOK, `{"workers":[{"id":"w-1","status":"online"},{"id":"w-2","status":"offline"}]}`},
		})
		c := client.New(srv.URL, "")
		got, err := c.ListWorkers()
		if err != nil {
			t.Fatalf("ListWorkers: %v", err)
		}
		if len(got) != 2 || got[0].ID != "w-1" || got[1].ID != "w-2" {
			t.Errorf("workers = %#v, want w-1 and w-2", got)
		}
	})

	srv := newFanoutServer(t, map[string]fanoutServer{
		"/api/v1/workers": {http.StatusServiceUnavailable, `{"message":"boom"}`},
	})
	c := client.New(srv.URL, "")
	if _, err := c.ListWorkers(); err == nil || err.Error() != "list workers failed: boom" {
		t.Errorf("error = %v, want %q", err, "list workers failed: boom")
	}

	srvEmpty := newFanoutServer(t, map[string]fanoutServer{
		"/api/v1/workers": {http.StatusServiceUnavailable, `{}`},
	})
	cEmpty := client.New(srvEmpty.URL, "")
	if _, err := cEmpty.ListWorkers(); err == nil || err.Error() != "list workers failed with status 503" {
		t.Errorf("error = %v, want %q", err, "list workers failed with status 503")
	}

	srvBad := newFanoutServer(t, map[string]fanoutServer{
		"/api/v1/workers": {http.StatusOK, "{"},
	})
	cBad := client.New(srvBad.URL, "")
	if _, err := cBad.ListWorkers(); err == nil || !strings.HasPrefix(err.Error(), "failed to decode response: ") {
		t.Errorf("error = %v, want the wrapped decode error", err)
	}
}

// TestGetWorker__serverAndDecodeErrors pins GetWorker's non-404 failure shapes:
// a classified server message, a bare status, and an undecodable success body.
func TestGetWorker__serverAndDecodeErrors(t *testing.T) {
	t.Run("server message", func(t *testing.T) {
		srv := newFanoutServer(t, map[string]fanoutServer{
			"/api/v1/workers/w-1": {http.StatusInternalServerError, `{"message":"boom"}`},
		})
		c := client.New(srv.URL, "")
		if _, err := c.GetWorker("w-1"); err == nil || err.Error() != "get worker failed: boom" {
			t.Errorf("error = %v, want %q", err, "get worker failed: boom")
		}
	})

	t.Run("bare status", func(t *testing.T) {
		srv := newFanoutServer(t, map[string]fanoutServer{
			"/api/v1/workers/w-1": {http.StatusServiceUnavailable, `{}`},
		})
		c := client.New(srv.URL, "")
		if _, err := c.GetWorker("w-1"); err == nil || err.Error() != "get worker failed with status 503" {
			t.Errorf("error = %v, want %q", err, "get worker failed with status 503")
		}
	})

	t.Run("malformed body", func(t *testing.T) {
		srv := newFanoutServer(t, map[string]fanoutServer{
			"/api/v1/workers/w-1": {http.StatusOK, "{"},
		})
		c := client.New(srv.URL, "")
		if _, err := c.GetWorker("w-1"); err == nil || !strings.HasPrefix(err.Error(), "failed to decode response: ") {
			t.Errorf("error = %v, want the wrapped decode error", err)
		}
	})
}

// TestListWorkersByEncoder__serverAndDecodeErrors pins the lookup's failure
// shapes: classified server message, bare status, undecodable success body.
func TestListWorkersByEncoder__serverAndDecodeErrors(t *testing.T) {
	t.Run("server message", func(t *testing.T) {
		srv := newFanoutServer(t, map[string]fanoutServer{
			"/api/v1/encoders/libx264/workers": {http.StatusServiceUnavailable, `{"message":"boom"}`},
		})
		c := client.New(srv.URL, "")
		if _, err := c.ListWorkersByEncoder("libx264"); err == nil || err.Error() != "list workers by encoder failed: boom" {
			t.Errorf("error = %v, want %q", err, "list workers by encoder failed: boom")
		}
	})

	t.Run("bare status", func(t *testing.T) {
		srv := newFanoutServer(t, map[string]fanoutServer{
			"/api/v1/encoders/libx264/workers": {http.StatusServiceUnavailable, `{}`},
		})
		c := client.New(srv.URL, "")
		if _, err := c.ListWorkersByEncoder("libx264"); err == nil || err.Error() != "list workers by encoder failed with status 503" {
			t.Errorf("error = %v, want %q", err, "list workers by encoder failed with status 503")
		}
	})

	t.Run("malformed body", func(t *testing.T) {
		srv := newFanoutServer(t, map[string]fanoutServer{
			"/api/v1/encoders/libx264/workers": {http.StatusOK, "{"},
		})
		c := client.New(srv.URL, "")
		if _, err := c.ListWorkersByEncoder("libx264"); err == nil || !strings.HasPrefix(err.Error(), "failed to decode response: ") {
			t.Errorf("error = %v, want the wrapped decode error", err)
		}
	})
}
