package httpapi

import (
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/go-chi/cors"
)

// devOrigins are the development servers of the console.
var devOrigins = []string{"http://localhost:5173", "http://localhost:5174", "http://127.0.0.1:5173", "http://127.0.0.1:5174"}

// devCORS lets a development console that does not proxy the API use it.
var devCORS = cors.Options{
	AllowedOrigins:   devOrigins,
	AllowedMethods:   []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions},
	AllowedHeaders:   []string{"Accept", "Authorization", "Content-Type"},
	AllowCredentials: true,
	MaxAge:           300,
}

// ownPages refuses a request from a page of another site: a console, as browsers do not apply CORS to WebSockets, or
// a change made with the cookie of whoever looks at that page. A client that is no browser sends no Origin.
func ownPages(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" && !slices.Contains(devOrigins, origin) {
			if from, err := url.Parse(origin); err != nil || !strings.EqualFold(from.Host, r.Host) {
				writeError(w, http.StatusForbidden, "ORIGIN_NOT_ALLOWED", "this is only allowed from the pages of this service")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
