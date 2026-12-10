package handlers_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/tsic404/rffmpeg/pkg/server/auth"
	"github.com/tsic404/rffmpeg/pkg/server/handlers"
)

// TestHealthProbeCredentialOnWire__returnsAnonymousBodyForEmptyShapes covers the
// health-probe judgement the retired runtime script carried: the probe decides by
// the credential VALUE on the wire, not by the field's presence. A probe that
// sends no field, an empty field, or a whitespace-only field parses to the empty
// value at the HTTP layer, so both probe paths must answer 200 with exactly the
// anonymous body {status}. The requests go over a real connection so the HTTP
// header-value trimming is part of the case, and the valid-token control proves
// the middleware and the authenticated body are both live in this stack.
func TestHealthProbeCredentialOnWire__returnsAnonymousBodyForEmptyShapes(t *testing.T) {
	const token = "secret-token"
	handler := handlers.New(nil, nil, "9.9.9", nil)

	router := chi.NewRouter()
	router.Use(auth.Middleware(token))
	router.Get("/health", handler.Health)
	router.Get("/api/v1/health", handler.Health)

	server := httptest.NewServer(router)
	defer server.Close()

	shapes := []struct {
		name   string
		header []string // nil leaves the field out entirely
	}{
		{name: "absent field", header: nil},
		{name: "present empty field", header: []string{""}},
		{name: "whitespace only field", header: []string{"   "}},
		{name: "tab only field", header: []string{"\t"}},
	}

	for _, path := range []string{"/health", "/api/v1/health"} {
		for _, shape := range shapes {
			t.Run(path+" "+shape.name, func(t *testing.T) {
				req, err := http.NewRequest(http.MethodGet, server.URL+path, nil)
				if err != nil {
					t.Fatalf("build request: %v", err)
				}
				if shape.header != nil {
					req.Header["Authorization"] = shape.header
				}

				resp, err := server.Client().Do(req)
				if err != nil {
					t.Fatalf("%s with %s: request failed: %v", path, shape.name, err)
				}
				defer resp.Body.Close()

				if resp.StatusCode != http.StatusOK {
					t.Fatalf("%s with %s: status = %d, want 200", path, shape.name, resp.StatusCode)
				}

				var body map[string]json.RawMessage
				if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
					t.Fatalf("%s with %s: decode body: %v", path, shape.name, err)
				}
				got := make([]string, 0, len(body))
				for key := range body {
					got = append(got, key)
				}
				slices.Sort(got)
				if want := []string{"status"}; !slices.Equal(got, want) {
					t.Errorf("%s with %s: body keys = %v, want %v", path, shape.name, got, want)
				}
			})
		}
	}

	// Control: the same stack answers the authenticated body when a valid
	// credential is sent, so the anonymous answers above are the middleware's
	// judgement rather than a stack that never authenticates.
	for _, path := range []string{"/health", "/api/v1/health"} {
		req, err := http.NewRequest(http.MethodGet, server.URL+path, nil)
		if err != nil {
			t.Fatalf("build request: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)

		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatalf("%s with valid token: request failed: %v", path, err)
		}

		var body map[string]json.RawMessage
		err = json.NewDecoder(resp.Body).Decode(&body)
		resp.Body.Close()
		if err != nil {
			t.Fatalf("%s with valid token: decode body: %v", path, err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s with valid token: status = %d, want 200", path, resp.StatusCode)
		}
		got := make([]string, 0, len(body))
		for key := range body {
			got = append(got, key)
		}
		slices.Sort(got)
		if want := []string{"auth_enabled", "status", "version"}; !slices.Equal(got, want) {
			t.Errorf("%s with valid token: body keys = %v, want %v", path, got, want)
		}
	}
}
