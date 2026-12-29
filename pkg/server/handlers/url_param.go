package handlers

import (
	"net/http"
	"net/url"

	"github.com/go-chi/chi/v5"
)

// pathParam returns a decoded route parameter. chi matches against the raw
// escaped path whenever RawPath is set, so a client-escaped ID arrives
// percent-encoded there while plain requests arrive decoded. Decode only the
// raw form so an ID containing a literal "%" is not decoded twice.
func pathParam(r *http.Request, key string) string {
	value := chi.URLParam(r, key)
	if r.URL.RawPath == "" {
		return value
	}
	decoded, err := url.PathUnescape(value)
	if err != nil {
		return value
	}
	return decoded
}
