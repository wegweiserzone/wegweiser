package api

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/wegweiserzone/wegweiser/internal/activity"
)

// caller is who a request turned out to come from. observe puts it into the
// request's context, and the authenticator below fills it in: what a middleware
// adds to a context never reaches the one around it.
type (
	callerKey struct{}
	caller    = activity.Caller
)

// noteCaller says who the request is from, for observe to count.
func noteCaller(ctx context.Context, sub *subject) {
	c, ok := ctx.Value(callerKey{}).(*caller)
	if !ok {
		return // the cluster port, where nothing is counted
	}
	c.Name = sub.name
	if sessionOf(ctx) != nil {
		c.Via = activity.ViaInterface
	}
}

// knownMethods are the ones counted by name. A client may send any other, up to
// a megabyte long and without a credential, and what is counted is kept for a
// day.
var knownMethods = []string{
	http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete,
	http.MethodConnect, http.MethodOptions, http.MethodTrace,
}

// observe counts and times every request the API's own listener answers,
// under the route pattern it matches (D59), and who called it (D63).
//
// The pattern is looked up in the router rather than read after routing,
// because a request refused for want of a token never reaches the routing,
// and a refusal is exactly what an operator looking at an attack wants to see
// under the route it was aimed at.
func (s *Server) observe(routes *chi.Mux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
		from := &caller{Via: activity.ViaOther}
		if isWeg(r) {
			from.Via = activity.ViaWeg
		}
		routes.ServeHTTP(ww, r.WithContext(context.WithValue(r.Context(), callerKey{}, from)))
		took := time.Since(started)

		// The path chi itself routes on: the escaped one, when there is one.
		path := r.URL.RawPath
		if path == "" {
			path = r.URL.Path
		}
		route := "unmatched"
		if rctx := chi.NewRouteContext(); routes.Match(rctx, r.Method, path) {
			route = rctx.RoutePattern()
		}
		method := r.Method
		if !slices.Contains(knownMethods, method) {
			method = "other"
		}
		code := ww.Status()
		if code == 0 {
			code = http.StatusOK
		}
		streaming := strings.HasPrefix(ww.Header().Get("Content-Type"), "text/event-stream")
		s.metrics.ObserveAPI(route, code, took, streaming)
		s.activity.Observe(activity.Request{
			At: s.now(), Route: activity.Route{Method: method, Path: strings.TrimPrefix(route, basePath)},
			Caller: *from, Code: code, Took: took, Stream: streaming,
			Spent: spentIn(ww.Header()),
		})
	})
}
