package handlers_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/tsic404/rffmpeg/pkg/protocol"
	"github.com/tsic404/rffmpeg/pkg/server/db"
	"github.com/tsic404/rffmpeg/pkg/server/handlers"
)

// seedCapabilityWorker registers one worker row carrying the raw ffmpeg info
// flag text the aggregation endpoints parse.
func seedCapabilityWorker(t *testing.T, h *handlers.Handler, id, name string, caps protocol.WorkerCapabilities) {
	t.Helper()
	if _, err := h.GetDB().CreateWorker(id, name, caps); err != nil {
		t.Fatalf("Failed to create worker %s: %v", id, err)
	}
}

// serveCapabilityEndpoint invokes an aggregation handler and returns the
// recorder. No chi route is needed: these handlers read only the query string.
func serveCapabilityEndpoint(t *testing.T, endpoint http.HandlerFunc, target string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	endpoint(rec, httptest.NewRequest("GET", target, nil))
	return rec
}

// assertSingleColumnText pins the hwaccels plain-text contract: one item per
// line and a trailing newline, no header. Aggregation deduplicates through a
// map, so the order of the lines is not part of the response promise.
func assertSingleColumnText(t *testing.T, rec *httptest.ResponseRecorder, want []string) {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/plain; charset=utf-8" {
		t.Errorf("Content-Type = %q, want text/plain; charset=utf-8", ct)
	}
	body := rec.Body.String()
	if !strings.HasSuffix(body, "\n") {
		t.Fatalf("body %q does not end with a newline", body)
	}
	got := strings.Split(strings.TrimSuffix(body, "\n"), "\n")
	assertSameLines(t, got, want)
}

// assertInfoFlagText pins writeInfoFlagText's output as reached through the
// codecs/filters/pix_fmts/formats handlers: "Header:\n" then one item per line.
// Item order is map-derived, so only the set and the line layout are asserted.
func assertInfoFlagText(t *testing.T, rec *httptest.ResponseRecorder, header string, want []string) {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/plain; charset=utf-8" {
		t.Errorf("Content-Type = %q, want text/plain; charset=utf-8", ct)
	}
	body := rec.Body.String()
	if !strings.HasSuffix(body, "\n") {
		t.Fatalf("body %q does not end with a newline", body)
	}
	lines := strings.Split(strings.TrimSuffix(body, "\n"), "\n")
	if len(lines) == 0 {
		t.Fatalf("body %q has no header line", body)
	}
	if lines[0] != header+":" {
		t.Errorf("header line = %q, want %q", lines[0], header+":")
	}
	assertSameLines(t, lines[1:], want)
}

// assertSameLines compares two line sets disregarding order.
func assertSameLines(t *testing.T, got, want []string) {
	t.Helper()
	got = slices.Clone(got)
	want = slices.Clone(want)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("lines = %v, want %v", got, want)
	}
}

func assertInfoFlagJSON(t *testing.T, rec *httptest.ResponseRecorder, want []string) {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	var resp handlers.InfoFlagResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	assertSameLines(t, resp.Items, want)
}

func TestListAllHwaccelsDefaultText__EmitsOneMethodPerLineWithTrailingNewline(t *testing.T) {
	h, _, cleanup := setupTest(t)
	defer cleanup()

	seedCapabilityWorker(t, h, "w-hw", "hw-worker", protocol.WorkerCapabilities{
		Encoders:      []string{"libx264"},
		FFmpegVersion: "6.0",
		Hwaccels: "Hardware acceleration methods:\n" +
			"cuda\n" +
			"vaapi\n" +
			"drm\n",
	})

	rec := serveCapabilityEndpoint(t, h.ListAllHwaccels, "/api/v1/hwaccels")
	assertSingleColumnText(t, rec, []string{"cuda", "vaapi", "drm"})
}

func TestListAllHwaccelsJSONTrue__ReturnsJSONHwaccelArray(t *testing.T) {
	h, _, cleanup := setupTest(t)
	defer cleanup()

	seedCapabilityWorker(t, h, "w-hw", "hw-worker", protocol.WorkerCapabilities{
		Encoders:      []string{"libx264"},
		FFmpegVersion: "6.0",
		Hwaccels:      "Hardware acceleration methods:\ncuda\nvaapi\n",
	})

	rec := serveCapabilityEndpoint(t, h.ListAllHwaccels, "/api/v1/hwaccels?json=true")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	var resp handlers.ListHwaccelsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	assertSameLines(t, resp.Hwaccels, []string{"cuda", "vaapi"})
}

func TestListAllHwaccelsJSONOne__ReturnsJSONHwaccelArray(t *testing.T) {
	h, _, cleanup := setupTest(t)
	defer cleanup()

	seedCapabilityWorker(t, h, "w-hw", "hw-worker", protocol.WorkerCapabilities{
		Encoders:      []string{"libx264"},
		FFmpegVersion: "6.0",
		Hwaccels:      "Hardware acceleration methods:\ncuda\n",
	})

	rec := serveCapabilityEndpoint(t, h.ListAllHwaccels, "/api/v1/hwaccels?json=1")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	var resp handlers.ListHwaccelsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	assertSameLines(t, resp.Hwaccels, []string{"cuda"})
}

// newClosedDBHandler builds a handler whose database is already closed, so
// aggregation queries fail and the endpoint takes its error branch.
func newClosedDBHandler(t *testing.T) *handlers.Handler {
	t.Helper()
	database, err := db.New(":memory:")
	if err != nil {
		t.Fatalf("Failed to create database: %v", err)
	}
	h := handlers.New(database, nil, "test", nil)
	if err := database.Close(); err != nil {
		t.Fatalf("Failed to close database: %v", err)
	}
	return h
}

func assertInternalErrorEnvelope(t *testing.T, rec *httptest.ResponseRecorder, wantMessage string) {
	t.Helper()
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500 (body %q)", rec.Code, rec.Body.String())
	}
	var resp protocol.ErrorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode error response %q: %v", rec.Body.String(), err)
	}
	if resp.Code != protocol.ErrCodeInternalError {
		t.Errorf("code = %q, want %q", resp.Code, protocol.ErrCodeInternalError)
	}
	if resp.Message != wantMessage {
		t.Errorf("message = %q, want %q", resp.Message, wantMessage)
	}
}

func TestListAllHwaccelsDatabaseError__ReturnsInternalErrorEnvelope(t *testing.T) {
	h := newClosedDBHandler(t)

	rec := serveCapabilityEndpoint(t, h.ListAllHwaccels, "/api/v1/hwaccels")
	assertInternalErrorEnvelope(t, rec, "Failed to get hwaccels")
}

func TestListAllEncodersDatabaseError__ReturnsInternalErrorEnvelope(t *testing.T) {
	h := newClosedDBHandler(t)

	rec := serveCapabilityEndpoint(t, h.ListAllEncoders, "/api/v1/encoders")
	assertInternalErrorEnvelope(t, rec, "Failed to get encoders")
}

func TestListAllDecodersDatabaseError__ReturnsInternalErrorEnvelope(t *testing.T) {
	h := newClosedDBHandler(t)

	rec := serveCapabilityEndpoint(t, h.ListAllDecoders, "/api/v1/decoders")
	assertInternalErrorEnvelope(t, rec, "Failed to get decoders")
}

const capabilityCodecsText = `Codecs:
 D..... = Decoding supported
 ------
 D.VI.S h264                 H.264 / AVC
 DEV.LS hevc_nvenc           NVIDIA NVENC HEVC encoder
`

const capabilityFiltersText = `Filters:
 T.. = Timeline support
 ------
 TS. scale             V->V       Scale the input video
 T.C yadif             V->V       Deinterlace the input image
`

const capabilityPixFmtsText = `Pixel formats:
 I.... = Supported Input format for conversion
 ------
 IO... yuv420p             planar YUV 4:2:0, 12bpp
 IO... yuv422p             planar YUV 4:2:2
`

const capabilityFormatsText = `File formats:
 D. = Demuxing supported
 --
 DE mp4                     MP4 (MPEG-4 Part 14)
 DE matroska                Matroska
`

func TestListAllCodecsDefaultText__PrintsHeaderThenCodecNames(t *testing.T) {
	h, _, cleanup := setupTest(t)
	defer cleanup()

	seedCapabilityWorker(t, h, "w-codecs", "codecs-worker", protocol.WorkerCapabilities{
		Encoders:      []string{"libx264"},
		FFmpegVersion: "6.0",
		Codecs:        capabilityCodecsText,
	})

	rec := serveCapabilityEndpoint(t, h.ListAllCodecs, "/api/v1/codecs")
	assertInfoFlagText(t, rec, "Codecs", []string{"h264", "hevc_nvenc"})
}

func TestListAllCodecsJSONOne__ReturnsJSONItemsObject(t *testing.T) {
	h, _, cleanup := setupTest(t)
	defer cleanup()

	seedCapabilityWorker(t, h, "w-codecs", "codecs-worker", protocol.WorkerCapabilities{
		Encoders:      []string{"libx264"},
		FFmpegVersion: "6.0",
		Codecs:        capabilityCodecsText,
	})

	rec := serveCapabilityEndpoint(t, h.ListAllCodecs, "/api/v1/codecs?json=1")
	assertInfoFlagJSON(t, rec, []string{"h264", "hevc_nvenc"})
}

func TestListAllCodecsEmpty__PrintsHeaderOnly(t *testing.T) {
	h, _, cleanup := setupTest(t)
	defer cleanup()

	rec := serveCapabilityEndpoint(t, h.ListAllCodecs, "/api/v1/codecs")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	if got, want := rec.Body.String(), "Codecs:\n"; got != want {
		t.Errorf("body = %q, want %q", got, want)
	}
}

func TestListAllCodecsJSONOneEmpty__ReturnsEmptyItemsArray(t *testing.T) {
	h, _, cleanup := setupTest(t)
	defer cleanup()

	rec := serveCapabilityEndpoint(t, h.ListAllCodecs, "/api/v1/codecs?json=1")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	if got, want := strings.TrimSpace(rec.Body.String()), `{"items":[]}`; got != want {
		t.Errorf("body = %q, want %q", got, want)
	}
}

func TestListAllFiltersDefaultText__PrintsHeaderThenFilterNames(t *testing.T) {
	h, _, cleanup := setupTest(t)
	defer cleanup()

	seedCapabilityWorker(t, h, "w-filters", "filters-worker", protocol.WorkerCapabilities{
		Encoders:      []string{"libx264"},
		FFmpegVersion: "6.0",
		Filters:       capabilityFiltersText,
	})

	rec := serveCapabilityEndpoint(t, h.ListAllFilters, "/api/v1/filters")
	assertInfoFlagText(t, rec, "Filters", []string{"scale", "yadif"})
}

func TestListAllFiltersJSONOne__ReturnsJSONItemsObject(t *testing.T) {
	h, _, cleanup := setupTest(t)
	defer cleanup()

	seedCapabilityWorker(t, h, "w-filters", "filters-worker", protocol.WorkerCapabilities{
		Encoders:      []string{"libx264"},
		FFmpegVersion: "6.0",
		Filters:       capabilityFiltersText,
	})

	rec := serveCapabilityEndpoint(t, h.ListAllFilters, "/api/v1/filters?json=1")
	assertInfoFlagJSON(t, rec, []string{"scale", "yadif"})
}

func TestListAllPixFmtsDefaultText__PrintsHeaderThenPixelFormatNames(t *testing.T) {
	h, _, cleanup := setupTest(t)
	defer cleanup()

	seedCapabilityWorker(t, h, "w-pixfmts", "pixfmts-worker", protocol.WorkerCapabilities{
		Encoders:      []string{"libx264"},
		FFmpegVersion: "6.0",
		PixFmts:       capabilityPixFmtsText,
	})

	rec := serveCapabilityEndpoint(t, h.ListAllPixFmts, "/api/v1/pix_fmts")
	assertInfoFlagText(t, rec, "Pixel formats", []string{"yuv420p", "yuv422p"})
}

func TestListAllPixFmtsEmpty__PrintsHeaderOnly(t *testing.T) {
	h, _, cleanup := setupTest(t)
	defer cleanup()

	rec := serveCapabilityEndpoint(t, h.ListAllPixFmts, "/api/v1/pix_fmts")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	if got, want := rec.Body.String(), "Pixel formats:\n"; got != want {
		t.Errorf("body = %q, want %q", got, want)
	}
}

func TestListAllPixFmtsJSONOne__ReturnsJSONItemsObject(t *testing.T) {
	h, _, cleanup := setupTest(t)
	defer cleanup()

	seedCapabilityWorker(t, h, "w-pixfmts", "pixfmts-worker", protocol.WorkerCapabilities{
		Encoders:      []string{"libx264"},
		FFmpegVersion: "6.0",
		PixFmts:       capabilityPixFmtsText,
	})

	rec := serveCapabilityEndpoint(t, h.ListAllPixFmts, "/api/v1/pix_fmts?json=1")
	assertInfoFlagJSON(t, rec, []string{"yuv420p", "yuv422p"})
}

func TestListAllFormatsDefaultText__PrintsHeaderThenFormatNames(t *testing.T) {
	h, _, cleanup := setupTest(t)
	defer cleanup()

	seedCapabilityWorker(t, h, "w-formats", "formats-worker", protocol.WorkerCapabilities{
		Encoders:      []string{"libx264"},
		FFmpegVersion: "6.0",
		Formats:       capabilityFormatsText,
	})

	rec := serveCapabilityEndpoint(t, h.ListAllFormats, "/api/v1/formats")
	assertInfoFlagText(t, rec, "File formats", []string{"mp4", "matroska"})
}

func TestListAllFormatsJSONOne__ReturnsJSONItemsObject(t *testing.T) {
	h, _, cleanup := setupTest(t)
	defer cleanup()

	seedCapabilityWorker(t, h, "w-formats", "formats-worker", protocol.WorkerCapabilities{
		Encoders:      []string{"libx264"},
		FFmpegVersion: "6.0",
		Formats:       capabilityFormatsText,
	})

	rec := serveCapabilityEndpoint(t, h.ListAllFormats, "/api/v1/formats?json=1")
	assertInfoFlagJSON(t, rec, []string{"mp4", "matroska"})
}
