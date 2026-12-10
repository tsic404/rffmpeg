package auth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

// TestHealthInvalidCredential__responseCarriesNoHealthFields pins the last
// branch of AC-49: a rejected credential is answered with the protocol error
// shape only, so the health body's status/version/auth_enabled fields never
// leak on an unauthenticated request.
func TestHealthInvalidCredential__responseCarriesNoHealthFields(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","version":"1.2.3","auth_enabled":true}`))
	})
	protected := Middleware("secret-token")(handler)

	for _, path := range []string{"/health", "/api/v1/health"} {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("Authorization", "Bearer wrong-token")
		rec := httptest.NewRecorder()
		protected.ServeHTTP(rec, req)

		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s status = %d, want 401", path, rec.Code)
		}
		var body map[string]json.RawMessage
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("%s body is not a JSON object: %v", path, err)
		}
		keys := make([]string, 0, len(body))
		for key := range body {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		if want := []string{"code", "message"}; !slices.Equal(keys, want) {
			t.Errorf("%s rejection body keys = %v, want %v (no health fields)", path, keys, want)
		}
	}
}
