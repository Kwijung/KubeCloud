package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestOwnPages(t *testing.T) {
	handler := ownPages(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	for origin, want := range map[string]int{
		"":                           204,
		"http://cloud.example:8080":  204,
		"https://Cloud.example:8080": 204, // TLS ends in front of the API
		"http://localhost:5173":      204,
		"http://cloud.example":       403,
		"http://evil.example":        403,
		"null":                       403,
	} {
		r := httptest.NewRequest(http.MethodGet, "http://cloud.example:8080/console/stream", nil)
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("%q: %d, want %d", origin, w.Code, want)
		}
	}
}
