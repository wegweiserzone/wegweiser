package api

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/activity"
	"github.com/wegweiserzone/wegweiser/internal/apply"
)

// timingHeader is where the answer to a write says where its time went, in
// milliseconds, the way a browser's own tools read it
// (https://www.w3.org/TR/server-timing/). A forwarded write brings back the
// leader's.
const timingHeader = "Server-Timing"

// timed has the answer to a write say where its time went
// (docs/decisions/d64-a-write-says-where-its-time-went.md).
func timed(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !writes[route(r)] {
			next.ServeHTTP(w, r)
			return
		}
		ctx, spent := apply.WithSpent(r.Context())
		next.ServeHTTP(&timingWriter{ResponseWriter: w, spent: spent}, r.WithContext(ctx))
	})
}

// timingWriter adds the header at the last moment there is, which is when the
// write is over and the answer begins.
type timingWriter struct {
	http.ResponseWriter
	spent *apply.Spent
	begun bool
}

func (w *timingWriter) WriteHeader(status int) {
	if !w.begun && w.spent.Total() > 0 {
		w.Header().Set(timingHeader, fmt.Sprintf("queue;dur=%.3f, log;dur=%.3f, work;dur=%.3f",
			millis(w.spent.Queue), millis(w.spent.Log), millis(w.spent.Work)))
	}
	w.begun = true
	w.ResponseWriter.WriteHeader(status)
}

func (w *timingWriter) Write(p []byte) (int, error) {
	if !w.begun {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(p)
}

// Unwrap is how [http.ResponseController] reaches what this wraps.
func (w *timingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// spentIn reads what [timed] wrote, here or at the leader. It is zero for
// anything but a write.
func spentIn(h http.Header) activity.Spent {
	var s activity.Spent
	for part := range strings.SplitSeq(h.Get(timingHeader), ",") {
		name, dur, _ := strings.Cut(strings.TrimSpace(part), ";dur=")
		ms, err := strconv.ParseFloat(dur, 64)
		if err != nil {
			continue
		}
		d := time.Duration(ms * float64(time.Millisecond))
		switch name {
		case "queue":
			s.Queue = d
		case "log":
			s.Log = d
		case "work":
			s.Work = d
		}
	}
	return s
}
