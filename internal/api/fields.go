package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"

	"github.com/wegweiserzone/wegweiser/internal/api/gen"
)

// sentBody is where a request's context has what was read of its body.
type sentBody struct{}

// keepBody keeps what is read of a request's JSON for [knownFields].
func keepBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == importPath {
			next.ServeHTTP(w, r)
			return
		}
		var sent bytes.Buffer
		r.Body = struct {
			io.Reader
			io.Closer
		}{io.TeeReader(r.Body, &sent), r.Body}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), sentBody{}, &sent)))
	})
}

// knownFields refuses a body with a field the operation does not have. The
// generated code reads past one, and a misspelled "disabled" would publish the
// record it was meant to hold back.
func knownFields(next gen.StrictHandlerFunc, _ string) gen.StrictHandlerFunc {
	return func(ctx context.Context, w http.ResponseWriter, r *http.Request, request any) (any, error) {
		sent, kept := ctx.Value(sentBody{}).(*bytes.Buffer)
		body := reflect.ValueOf(request).FieldByName("Body")
		if kept && sent.Len() > 0 && body.Kind() == reflect.Pointer {
			dec := json.NewDecoder(sent)
			dec.DisallowUnknownFields()
			if err := dec.Decode(reflect.New(body.Type().Elem()).Interface()); err != nil {
				if field, unknown := strings.CutPrefix(err.Error(), "json: unknown field "); unknown {
					return nil, badRequest("%s is not a field of this request", field)
				}
				return nil, badRequest("%v", err)
			}
		}
		return next(ctx, w, r, request)
	}
}
