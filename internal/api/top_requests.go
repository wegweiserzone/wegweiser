package api

import (
	"cmp"
	"context"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/oapi-codegen/nullable"

	"github.com/wegweiserzone/wegweiser/internal/activity"
	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/traffic"
)

// GetTopRequests answers with who called this member's API and how it went,
// and in a cluster with the sum over every member, unless another member is
// the one asking
// (docs/decisions/d63-who-calls-the-api-is-kept-for-a-day-in-memory.md).
func (s *Server) GetTopRequests(
	ctx context.Context, req gen.GetTopRequestsRequestObject,
) (gen.GetTopRequestsResponseObject, error) {
	if err := requireAdmin(ctx, "reading who calls the API"); err != nil {
		return nil, err
	}
	rng := traffic.Range("1h")
	if req.Params.Range != nil {
		rng = traffic.Range(*req.Params.Range)
	}
	limit := defaultTop
	if req.Params.Limit != nil {
		limit = *req.Params.Limit
	}
	if limit < 1 || limit > activity.MaxLimit {
		return nil, badRequest("limit is between 1 and %d", activity.MaxLimit)
	}

	alone := s.cluster == nil || ctx.Value(viaClusterPort{}) != nil
	reach := limit
	if !alone {
		// What is in nobody's first ten may be in the first ten of the sum.
		reach = activity.MaxLimit
	}
	top, err := s.activity.View(rng, reach)
	if errors.Is(err, traffic.ErrUnknownRange) {
		return nil, badRequest("%v", err)
	}
	if err != nil {
		return nil, internal(err)
	}
	member := nullable.NewNullNullable[string]()
	if s.cluster != nil {
		id, _ := s.cluster.Member()
		member = nullable.NewNullableWithValue(id)
	}
	own := topRequests(rng, member, &top)
	if alone {
		return gen.GetTopRequests200JSONResponse(own), nil
	}
	path := "/requests/top?" + url.Values{"range": {string(rng)}, "limit": {strconv.Itoa(activity.MaxLimit)}}.Encode()
	theirs, err := askForLists(ctx, s, path, "its version does not count who calls the API",
		func(member nullable.Nullable[string], trouble *string) gen.TopRequests {
			return gen.TopRequests{Members: []gen.TopRequestsMember{{Member: member, Trouble: trouble}}}
		})
	if err != nil {
		return nil, err
	}
	return gen.GetTopRequests200JSONResponse(sumRequests(append([]gen.TopRequests{own}, theirs...), limit)), nil
}

// sumRequests adds the members' lists up, the member asked first, which every
// other one was asked on behalf of.
func sumRequests(all []gen.TopRequests, limit int) gen.TopRequests {
	out := gen.TopRequests{Range: all[0].Range, From: all[0].From, To: all[0].To, Members: []gen.TopRequestsMember{}}
	for i := range all {
		a := &all[i]
		out.Total += a.Total
		out.Refused += a.Refused
		out.Failed += a.Failed
		out.Rejected += a.Rejected
		out.Blocked += a.Blocked
		out.Members = append(out.Members, a.Members...)
		for _, m := range a.Members {
			if m.From != nil && m.From.Before(out.From) {
				out.From = *m.From
			}
		}
	}
	slices.SortFunc(out.Members, func(a, b gen.TopRequestsMember) int {
		return cmp.Compare(orEmpty(a.Member), orEmpty(b.Member))
	})
	out.Routes = merged(all, limit, func(t *gen.TopRequests) []gen.RouteRequests { return t.Routes },
		func(r *gen.RouteRequests) activity.Route { return activity.Route{Method: r.Method, Path: r.Path} },
		func(into, r *gen.RouteRequests) {
			if timed := into.Timed + r.Timed; timed > 0 {
				into.MeanMs = (into.MeanMs*float64(into.Timed) + r.MeanMs*float64(r.Timed)) / float64(timed)
			}
			into.Timed += r.Timed
			into.SlowestMs = max(into.SlowestMs, r.SlowestMs)
			into.Count += r.Count
			into.Refused += r.Refused
			into.Failed += r.Failed
		},
		func(r *gen.RouteRequests) int { return r.Count })
	out.Callers = merged(all, limit, func(t *gen.TopRequests) []gen.CallerRequests { return t.Callers },
		func(c *gen.CallerRequests) activity.Caller {
			return activity.Caller{Name: orEmpty(c.Name), Via: activity.Via(c.Via)}
		},
		func(into, c *gen.CallerRequests) {
			into.Count += c.Count
			into.Refused += c.Refused
			into.Failed += c.Failed
		},
		func(c *gen.CallerRequests) int { return c.Count })
	out.Addresses = merged(all, limit, func(t *gen.TopRequests) []gen.FailedSignIns { return t.Addresses },
		func(f *gen.FailedSignIns) string { return f.Address },
		func(into, f *gen.FailedSignIns) {
			into.Rejected += f.Rejected
			into.Blocked += f.Blocked
			if f.Last.After(into.Last) {
				into.Last = f.Last
			}
		},
		func(f *gen.FailedSignIns) int { return f.Rejected + f.Blocked })

	requests := func(list func(*gen.TopRequests) []gen.ApiRequest, order func(a, b gen.ApiRequest) int) []gen.ApiRequest {
		rows := []gen.ApiRequest{}
		for i := range all {
			rows = append(rows, list(&all[i])...)
		}
		slices.SortStableFunc(rows, order)
		return rows[:min(len(rows), limit)]
	}
	out.Slowest = requests(func(t *gen.TopRequests) []gen.ApiRequest { return t.Slowest },
		func(a, b gen.ApiRequest) int { return cmp.Compare(b.Ms, a.Ms) })
	out.Failures = requests(func(t *gen.TopRequests) []gen.ApiRequest { return t.Failures },
		func(a, b gen.ApiRequest) int { return b.At.Compare(a.At) })
	return out
}

// topRequests is one member's lists as the API writes them.
func topRequests(rng traffic.Range, member nullable.Nullable[string], top *activity.Top) gen.TopRequests {
	out := gen.TopRequests{
		Range: gen.TopRequestsRange(rng), From: top.From, To: top.To,
		Total: top.Total.N, Refused: top.Total.Refused, Failed: top.Total.Failed,
		Rejected: top.SignIns.Rejected, Blocked: top.SignIns.Blocked,
		Routes:    make([]gen.RouteRequests, len(top.Routes)),
		Callers:   make([]gen.CallerRequests, len(top.Callers)),
		Addresses: make([]gen.FailedSignIns, len(top.Addresses)),
		Slowest:   apiRequests(member, top.Slowest),
		Failures:  apiRequests(member, top.Failures),
		Members:   []gen.TopRequestsMember{{Member: member, Total: top.Total.N, From: &top.From}},
	}
	for i, r := range top.Routes {
		out.Routes[i] = gen.RouteRequests{
			Method: r.Key.Method, Path: r.Key.Path,
			Count: r.Value.N, Refused: r.Value.Refused, Failed: r.Value.Failed,
			Timed: r.Value.Timed, SlowestMs: millis(r.Value.Slowest),
		}
		if r.Value.Timed > 0 {
			out.Routes[i].MeanMs = millis(r.Value.Busy) / float64(r.Value.Timed)
		}
	}
	for i, c := range top.Callers {
		out.Callers[i] = gen.CallerRequests{
			Name: textOrNull(c.Key.Name), Via: gen.CallerVia(c.Key.Via),
			Count: c.Value.N, Refused: c.Value.Refused, Failed: c.Value.Failed,
		}
	}
	for i, a := range top.Addresses {
		out.Addresses[i] = gen.FailedSignIns{
			Address: a.Key, Rejected: a.Value.Rejected, Blocked: a.Value.Blocked, Last: a.Value.Last,
		}
	}
	return out
}

func apiRequests(member nullable.Nullable[string], list []activity.Request) []gen.ApiRequest {
	out := make([]gen.ApiRequest, len(list))
	for i := range list {
		r := &list[i]
		out[i] = gen.ApiRequest{
			At: r.At, Member: member, Method: r.Route.Method, Path: r.Route.Path,
			Caller: textOrNull(r.Caller.Name), Via: gen.CallerVia(r.Caller.Via),
			Status: r.Code, Ms: millis(r.Took),
		}
		if r.Spent != (activity.Spent{}) {
			out[i].Spent = &gen.WriteSpent{
				QueueMs: millis(r.Spent.Queue), LogMs: millis(r.Spent.Log), WorkMs: millis(r.Spent.Work),
			}
		}
	}
	return out
}

func millis(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }
