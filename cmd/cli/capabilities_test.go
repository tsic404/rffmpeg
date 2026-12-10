package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tsic404/rffmpeg/pkg/cli/config"
)

// capabilityRoute is one canned answer from the fake capability server.
type capabilityRoute struct {
	status int
	body   string
}

// newCapabilityQueryServer answers /api/v1/health with 200 and every other path
// from routes, so runCapabilityQuery reaches the capability endpoints.
func newCapabilityQueryServer(t *testing.T, routes map[string]capabilityRoute) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/health" {
			w.WriteHeader(http.StatusOK)
			return
		}
		route, ok := routes[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(route.status)
		_, _ = w.Write([]byte(route.body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

const wantEncoderDecoderHeaderOutput = " Encoders: ------\n" +
	" V..... = Video\n" +
	" A..... = Audio\n" +
	" S..... = Subtitle\n" +
	" .F.... = Frame-level multithreading\n" +
	" ..S... = Slice-level multithreading\n" +
	" ...X.. = Experimental\n" +
	" ....B. = Draw horizontal band\n" +
	" .....D = Direct rendering\n" +
	" ------\n"

const wantCodecsLegend = " V..... = Video\n" +
	" A..... = Audio\n" +
	" S..... = Subtitle\n" +
	" .F.... = Frame-level multithreading\n" +
	" ..S... = Slice-level multithreading\n" +
	" ...X.. = Experimental\n" +
	" ....B. = Draw horizontal band\n" +
	" .....D = Direct rendering\n" +
	" ------\n"

func wantCodecsSection(section string) string {
	return "\n " + section + ":\n" + wantCodecsLegend
}

func wantCodecLine(flags, name, description string) string {
	return fmt.Sprintf("%s %-22s %s\n", flags, name, description)
}

const encodersJSON = `{"encoders":[{"name":"libx264","description":"H.264 (AVC)","type":"video"},{"name":"aac","description":"AAC","type":"audio"}]}`
const decodersJSON = `{"decoders":[{"name":"h264","description":"H.264 (AVC)","type":"video"},{"name":"aac","description":"AAC","type":"audio"}]}`

var encoderLines = wantCodecLine("V.....", "libx264", "H.264 (AVC)") +
	wantCodecLine("A.....", "aac", "AAC")

var decoderLines = wantCodecLine("V.....", "h264", "H.264 (AVC)") +
	wantCodecLine("A.....", "aac", "AAC")

func capabilityRoutes() map[string]capabilityRoute {
	return map[string]capabilityRoute{
		"/api/v1/encoders": {http.StatusOK, encodersJSON},
		"/api/v1/decoders": {http.StatusOK, decodersJSON},
		"/api/v1/hwaccels": {http.StatusOK, "cuda\nvaapi\n"},
		"/api/v1/filters":  {http.StatusOK, "Filters:\naformat\nscale\n"},
		"/api/v1/pix_fmts": {http.StatusOK, "Pixel formats:\nyuv420p\nyuv444p\n"},
		"/api/v1/formats":  {http.StatusOK, "File formats:\nmatroska\nmp4\n"},
	}
}

// TestRunCapabilityQuery__printsServerListsInTextFormat pins the text output of
// every server-backed capability query: exactly the server-provided lines under
// their documented header, with nothing else on stdout and nothing on stderr.
func TestRunCapabilityQuery__printsServerListsInTextFormat(t *testing.T) {
	cases := []struct {
		flag string
		want string
	}{
		{"-encoders", wantEncoderDecoderHeaderOutput + encoderLines},
		{"-decoders", wantEncoderDecoderHeaderOutput + decoderLines},
		{"-codecs", wantCodecsSection("Encoders") + encoderLines + wantCodecsSection("Decoders") + decoderLines},
		{"-hwaccels", "cuda\nvaapi\n"},
		{"-filters", "Filters:\naformat\nscale\n"},
		{"-pix_fmts", "Pixel formats:\nyuv420p\nyuv444p\n"},
		{"-formats", "File formats:\nmatroska\nmp4\n"},
	}
	for _, tc := range cases {
		t.Run(tc.flag, func(t *testing.T) {
			srv := newCapabilityQueryServer(t, capabilityRoutes())
			cfg := &config.Config{ServerURL: srv.URL, InfoFormat: config.InfoFormatText}

			var code int
			stderr := captureStderr(func() {
				stdout := captureStdout(func() { code = runCapabilityQuery(cfg, tc.flag) })
				if stdout != tc.want {
					t.Errorf("stdout = %q, want %q", stdout, tc.want)
				}
			})
			if code != ExitSuccess {
				t.Errorf("exit code = %d, want %d", code, ExitSuccess)
			}
			if stderr != "" {
				t.Errorf("stderr = %q, want empty", stderr)
			}
		})
	}
}

// TestRunCapabilityQuery__emptyServerListsReportNoCapabilities pins the
// empty-cluster answer: each query exits successfully, prints no data lines and
// names the empty capability family on stderr.
func TestRunCapabilityQuery__emptyServerListsReportNoCapabilities(t *testing.T) {
	routes := map[string]capabilityRoute{
		"/api/v1/encoders": {http.StatusOK, `{"encoders":[]}`},
		"/api/v1/decoders": {http.StatusOK, `{"decoders":[]}`},
		"/api/v1/hwaccels": {http.StatusOK, ""},
		"/api/v1/filters":  {http.StatusOK, ""},
		"/api/v1/pix_fmts": {http.StatusOK, ""},
		"/api/v1/formats":  {http.StatusOK, ""},
	}
	cases := []struct {
		flag       string
		wantStderr string
		wantStdout string
	}{
		{"-encoders", "No encoders available\n", ""},
		{"-decoders", "No decoders available\n", ""},
		{"-codecs", "No encoders available\nNo decoders available\n", wantCodecsSection("Encoders") + wantCodecsSection("Decoders")},
		{"-hwaccels", "No hwaccels available\n", ""},
		{"-filters", "No filters available\n", ""},
		{"-pix_fmts", "No pixel formats available\n", ""},
		{"-formats", "No formats available\n", ""},
	}
	for _, tc := range cases {
		t.Run(tc.flag, func(t *testing.T) {
			srv := newCapabilityQueryServer(t, routes)
			cfg := &config.Config{ServerURL: srv.URL, InfoFormat: config.InfoFormatText}

			var code int
			stderr := captureStderr(func() {
				stdout := captureStdout(func() { code = runCapabilityQuery(cfg, tc.flag) })
				if stdout != tc.wantStdout {
					t.Errorf("stdout = %q, want %q", stdout, tc.wantStdout)
				}
			})
			if code != ExitSuccess {
				t.Errorf("exit code = %d, want %d", code, ExitSuccess)
			}
			if stderr != tc.wantStderr {
				t.Errorf("stderr = %q, want %q", stderr, tc.wantStderr)
			}
		})
	}
}

// TestRunCapabilityQuery__serverErrorExitsError pins the failure contract: when
// the server answers the capability endpoint with an error, the query exits
// non-zero and prints the query, the server message and the fallback opt-in.
func TestRunCapabilityQuery__serverErrorExitsError(t *testing.T) {
	routes := map[string]capabilityRoute{
		"/api/v1/encoders": {http.StatusInternalServerError, `{"message":"boom"}`},
	}
	srv := newCapabilityQueryServer(t, routes)
	cfg := &config.Config{ServerURL: srv.URL, InfoFormat: config.InfoFormatText}

	var code int
	stderr := captureStderr(func() {
		stdout := captureStdout(func() { code = runCapabilityQuery(cfg, "-encoders") })
		if stdout != "" {
			t.Errorf("stdout = %q, want empty on server error", stdout)
		}
	})
	if code != ExitError {
		t.Errorf("exit code = %d, want %d", code, ExitError)
	}
	want := "Error: -encoders server query failed: list encoders failed: boom\n" +
		"Hint: this list comes from the cluster; set " + config.EnvLocalFallback + "=1 to list the LOCAL ffmpeg's capabilities instead.\n"
	if stderr != want {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}
}

// TestRunCapabilityQuery__unreachableServerExitsError pins the unreachable-server
// path for the plain list queries: no stdout, a non-zero exit, and a stderr
// naming the query and the local-fallback opt-in.
func TestRunCapabilityQuery__unreachableServerExitsError(t *testing.T) {
	for _, flag := range []string{"-hwaccels", "-filters", "-pix_fmts", "-formats"} {
		t.Run(flag, func(t *testing.T) {
			cfg := &config.Config{ServerURL: "http://127.0.0.1:1", InfoFormat: config.InfoFormatText}

			var code int
			stderr := captureStderr(func() {
				stdout := captureStdout(func() { code = runCapabilityQuery(cfg, flag) })
				if stdout != "" {
					t.Errorf("stdout = %q, want empty without a server", stdout)
				}
			})
			if code != ExitError {
				t.Errorf("exit code = %d, want %d", code, ExitError)
			}
			if !strings.Contains(stderr, "Error: "+flag+" server query failed:") {
				t.Errorf("stderr = %q, want the %s query failure", stderr, flag)
			}
			if !strings.Contains(stderr, config.EnvLocalFallback+"=1") {
				t.Errorf("stderr = %q, want the %s opt-in hint", stderr, config.EnvLocalFallback)
			}
		})
	}
}

// TestRunCapabilityQuery__unknownFlagExitsError pins the unknown-name branch: a
// capability query the CLI does not implement fails and names the flag.
func TestRunCapabilityQuery__unknownFlagExitsError(t *testing.T) {
	cfg := &config.Config{ServerURL: "http://127.0.0.1:1", InfoFormat: config.InfoFormatText}

	var code int
	stdout := captureStdout(func() {
		stderr := captureStderr(func() { code = runCapabilityQuery(cfg, "-bogus") })
		if want := "Error: unknown capability query: -bogus\n"; stderr != want {
			t.Errorf("stderr = %q, want %q", stderr, want)
		}
	})
	if stdout != "" {
		t.Errorf("stdout = %q, want empty", stdout)
	}
	if code != ExitError {
		t.Errorf("exit code = %d, want %d", code, ExitError)
	}
}

// TestPrintCodecsHeader__writesExactSectionHeader pins the -codecs section
// separator: the section name and the ffmpeg capability legend, byte for byte.
func TestPrintCodecsHeader__writesExactSectionHeader(t *testing.T) {
	got := captureStdout(func() { printCodecsHeader("Encoders") })
	if got != wantCodecsSection("Encoders") {
		t.Errorf("header = %q, want %q", got, wantCodecsSection("Encoders"))
	}
}

// TestJSONEncodeToStdout__writeFailureExitsError pins the encode failure path:
// when the stdout encoder cannot write, the command reports it and exits
// non-zero instead of claiming success.
func TestJSONEncodeToStdout__writeFailureExitsError(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	r.Close()
	defer w.Close()

	var code int
	stderr := captureStderr(func() {
		code = jsonEncodeToStdout(json.NewEncoder(w), map[string]string{"key": "value"})
	})
	if code != ExitError {
		t.Errorf("exit code = %d, want %d", code, ExitError)
	}
	if !strings.HasPrefix(stderr, "Error encoding JSON: ") {
		t.Errorf("stderr = %q, want the JSON encode error", stderr)
	}
}

// installFfmpegStub writes an executable ffmpeg into a fresh temp dir, puts
// that dir first on PATH for the test, and returns the file the stub appends
// its arguments to. The stub prints diag to stderr when diag is non-empty and
// exits with code, so no real ffmpeg is involved.
func installFfmpegStub(t *testing.T, diag string, code int) string {
	t.Helper()
	dir := t.TempDir()
	argsFile := filepath.Join(dir, "ffmpeg-args.log")

	var script strings.Builder
	script.WriteString("#!/bin/sh\n")
	fmt.Fprintf(&script, "printf '%%s\\n' \"$@\" >> %q\n", argsFile)
	if diag != "" {
		fmt.Fprintf(&script, "printf '%%s\\n' %q >&2\n", diag)
	}
	fmt.Fprintf(&script, "exit %d\n", code)

	if err := os.WriteFile(filepath.Join(dir, "ffmpeg"), []byte(script.String()), 0o755); err != nil {
		t.Fatalf("write ffmpeg stub: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return argsFile
}

// wantStubArgs asserts the stub received exactly the given arguments.
func wantStubArgs(t *testing.T, argsFile string, want ...string) {
	t.Helper()
	data, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("read stub arguments: %v", err)
	}
	if got := strings.Fields(string(data)); !slices.Equal(got, want) {
		t.Errorf("ffmpeg stub args = %v, want %v", got, want)
	}
}

// TestRunLocalFfmpegInfo__unknownFlagExitsError pins the local-info failure
// path: a PATH ffmpeg stub rejecting the flag is reported with the wrapper
// prefix and its own diagnostic, and the query exits non-zero.
func TestRunLocalFfmpegInfo__unknownFlagExitsError(t *testing.T) {
	const flag = "-this_flag_does_not_exist"
	const diag = "Unrecognized option '-this_flag_does_not_exist'."
	argsFile := installFfmpegStub(t, diag, 1)

	var code int
	stderr := captureStderr(func() { code = runLocalFfmpegInfo(flag) })

	wantStubArgs(t, argsFile, flag)
	if code != ExitError {
		t.Errorf("exit code = %d, want %d", code, ExitError)
	}
	if !strings.Contains(stderr, "Error running ffmpeg "+flag+": ") {
		t.Errorf("stderr = %q, want the local ffmpeg failure prefix", stderr)
	}
	if !strings.Contains(stderr, diag) {
		t.Errorf("stderr = %q, want the stub diagnostic %q", stderr, diag)
	}
}

// TestRunLocalFfmpegPassthrough__unknownFlagExitsError pins the passthrough
// failure path for the capability queries: a PATH ffmpeg stub rejecting the
// flag exits non-zero and is reported with the wrapper prefix and diagnostic.
func TestRunLocalFfmpegPassthrough__unknownFlagExitsError(t *testing.T) {
	const flag = "-this_flag_does_not_exist"
	const diag = "Unrecognized option '-this_flag_does_not_exist'."
	argsFile := installFfmpegStub(t, diag, 1)

	var code int
	stderr := captureStderr(func() { code = runLocalFfmpegPassthrough(flag) })

	wantStubArgs(t, argsFile, flag)
	if code != ExitError {
		t.Errorf("exit code = %d, want %d", code, ExitError)
	}
	if !strings.Contains(stderr, "Error running ffmpeg "+flag+": ") {
		t.Errorf("stderr = %q, want the local ffmpeg failure prefix", stderr)
	}
	if !strings.Contains(stderr, diag) {
		t.Errorf("stderr = %q, want the stub diagnostic %q", stderr, diag)
	}
}

// TestRunLocalFfmpegInfo__exitCodeFollowsStubResult is the discriminating pair
// for the rejection tests above: the same query flag succeeds against a stub
// that exits 0, so ExitError tracks the stub's rejection rather than merely an
// invocation.
func TestRunLocalFfmpegInfo__exitCodeFollowsStubResult(t *testing.T) {
	const flag = "-this_flag_does_not_exist"

	t.Run("accepting stub", func(t *testing.T) {
		argsFile := installFfmpegStub(t, "", ExitSuccess)

		var code int
		stderr := captureStderr(func() { code = runLocalFfmpegInfo(flag) })

		wantStubArgs(t, argsFile, flag)
		if code != ExitSuccess {
			t.Errorf("exit code = %d, want %d", code, ExitSuccess)
		}
		if stderr != "" {
			t.Errorf("stderr = %q, want empty", stderr)
		}
	})

	t.Run("rejecting stub", func(t *testing.T) {
		installFfmpegStub(t, "Unrecognized option '-this_flag_does_not_exist'.", 1)

		var code int
		_ = captureStderr(func() { code = runLocalFfmpegInfo(flag) })

		if code != ExitError {
			t.Errorf("exit code = %d, want %d", code, ExitError)
		}
	})
}

// TestRunCapabilityQuery__printsServerListsInJSONFormat pins the JSON output of
// every server-backed capability query: one document, the documented key, and
// exactly the server-provided entries in order.
func TestRunCapabilityQuery__printsServerListsInJSONFormat(t *testing.T) {
	routes := map[string]capabilityRoute{
		"/api/v1/encoders": {http.StatusOK, encodersJSON},
		"/api/v1/decoders": {http.StatusOK, decodersJSON},
		"/api/v1/hwaccels": {http.StatusOK, "cuda\nvaapi\n"},
		"/api/v1/filters":  {http.StatusOK, `{"items":["aformat","scale"]}`},
		"/api/v1/pix_fmts": {http.StatusOK, `{"items":["yuv420p","yuv444p"]}`},
		"/api/v1/formats":  {http.StatusOK, `{"items":["matroska","mp4"]}`},
	}
	cases := []struct {
		flag string
		key  string
		want []string
	}{
		{"-encoders", "encoders", []string{"libx264", "aac"}},
		{"-decoders", "decoders", []string{"h264", "aac"}},
		{"-codecs", "codecs", []string{"libx264", "aac", "h264", "aac"}},
		{"-hwaccels", "hwaccels", []string{"cuda", "vaapi"}},
		{"-filters", "filters", []string{"aformat", "scale"}},
		{"-pix_fmts", "pix_fmts", []string{"yuv420p", "yuv444p"}},
		{"-formats", "formats", []string{"matroska", "mp4"}},
	}
	for _, tc := range cases {
		t.Run(tc.flag, func(t *testing.T) {
			srv := newCapabilityQueryServer(t, routes)
			cfg := &config.Config{ServerURL: srv.URL, InfoFormat: config.InfoFormatJSON}

			var code int
			stderr := captureStderr(func() {
				stdout := captureStdout(func() { code = runCapabilityQuery(cfg, tc.flag) })

				var doc map[string]json.RawMessage
				if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
					t.Fatalf("stdout is not one JSON document: %v (%q)", err, stdout)
				}
				raw, ok := doc[tc.key]
				if !ok {
					t.Fatalf("document has no %q key: %q", tc.key, stdout)
				}
				var items []interface{}
				if err := json.Unmarshal(raw, &items); err != nil {
					t.Fatalf("key %q is not an array: %v", tc.key, err)
				}
				var got []string
				for _, item := range items {
					if obj, ok := item.(map[string]interface{}); ok {
						got = append(got, obj["name"].(string))
						continue
					}
					got = append(got, item.(string))
				}
				if strings.Join(got, ",") != strings.Join(tc.want, ",") {
					t.Errorf("%s = %v, want %v", tc.key, got, tc.want)
				}
			})
			if code != ExitSuccess {
				t.Errorf("exit code = %d, want %d", code, ExitSuccess)
			}
			if stderr != "" {
				t.Errorf("stderr = %q, want empty", stderr)
			}
		})
	}
}
