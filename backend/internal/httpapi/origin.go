package httpapi

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// devOrigins are the development servers of the console.
var devOrigins = []string{"http://localhost:5173", "http://localhost:5174", "http://127.0.0.1:5173", "http://127.0.0.1:5174"}

// ownPages refuses a WebSocket opened by a page of another site. Browsers do not apply CORS to those. A client that
// is no browser sends no Origin.
func ownPages(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" && !slices.Contains(devOrigins, origin) {
			if from, err := url.Parse(origin); err != nil || !strings.EqualFold(from.Host, r.Host) {
				writeError(w, http.StatusForbidden, "ORIGIN_NOT_ALLOWED", "a console is only opened from the pages of this service")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
