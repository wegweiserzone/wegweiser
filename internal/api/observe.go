package api

import (
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

// observe counts and times every request the API's own listener answers,
// under the route pattern it matches (D59).
//
// The pattern is looked up in the router rather than read after routing,
// because a request refused for want of a token never reaches the routing,
// and a refusal is exactly what an operator looking at an attack wants to see
// under the route it was aimed at.
func (s *Server) observe(routes *chi.Mux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
		routes.ServeHTTP(ww, r)

		// The path chi itself routes on: the escaped one, when there is one.
		path := r.URL.RawPath
		if path == "" {
			path = r.URL.Path
		}
		route := "unmatched"
		if rctx := chi.NewRouteContext(); routes.Match(rctx, r.Method, path) {
			route = rctx.RoutePattern()
		}
		code := ww.Status()
		if code == 0 {
			code = http.StatusOK
		}
		streaming := strings.HasPrefix(ww.Header().Get("Content-Type"), "text/event-stream")
		s.metrics.ObserveAPI(route, code, time.Since(started), streaming)
	})
}
