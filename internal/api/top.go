package api

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"sync"

	"github.com/oapi-codegen/nullable"

	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/cluster"
	"github.com/wegweiserzone/wegweiser/internal/traffic"
)

// defaultTop is how long a list is when nobody says.
const defaultTop = 10

// GetTopQueries answers with who asked this member for what, and in a cluster
// with the sum over every member, unless another member is the one asking
// (docs/decisions/d62-who-asks-is-kept-for-a-day-in-memory.md).
func (s *Server) GetTopQueries(
	ctx context.Context, req gen.GetTopQueriesRequestObject,
) (gen.GetTopQueriesResponseObject, error) {
	if s.traffic == nil {
		return nil, &apiError{
			status: http.StatusNotFound,
			kind:   typeNotFound,
			title:  "Not found",
			detail: "this server does not count who asks",
		}
	}
	rng := traffic.Range("1h")
	if req.Params.Range != nil {
		rng = traffic.Range(*req.Params.Range)
	}
	limit := defaultTop
	if req.Params.Limit != nil {
		limit = *req.Params.Limit
	}
	if limit < 1 || limit > traffic.MaxLimit {
		return nil, badRequest("limit is between 1 and %d", traffic.MaxLimit)
	}

	alone := s.cluster == nil || ctx.Value(viaClusterPort{}) != nil
	reach := limit
	if !alone {
		// What is in nobody's first ten may be in the first ten of the sum.
		reach = traffic.MaxLimit
	}
	top, err := s.traffic.View(rng, reach)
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
	own := topQueries(rng, member, &top)
	if alone {
		return gen.GetTopQueries200JSONResponse(own), nil
	}
	all, err := s.askForTop(ctx, own)
	if err != nil {
		return nil, err
	}
	return gen.GetTopQueries200JSONResponse(sumTop(all, limit)), nil
}

// askForTop asks every other member but a witness, which answers no queries,
// for its lists, all at once. One that has none to give is in the answer with
// the reason and nothing else, because a sum that left it out silently would
// read as the whole cluster's.
func (s *Server) askForTop(ctx context.Context, own gen.TopQueries) ([]gen.TopQueries, error) {
	st, err := s.cluster.Status(ctx)
	if err != nil {
		return nil, err
	}
	identity, err := forwardedAs(subjectOf(ctx))
	if err != nil {
		return nil, err
	}
	self, _ := s.cluster.Member()
	client := &http.Client{Transport: s.forwardTransport, Timeout: memberWait}
	path := "/queries/top?" + url.Values{
		"range": {string(own.Range)}, "limit": {strconv.Itoa(traffic.MaxLimit)},
	}.Encode()

	answers := make([]gen.TopQueries, len(st.Members))
	var wg sync.WaitGroup
	for i, m := range st.Members {
		if m.ID == self || cluster.IsWitness(m.ID) {
			continue
		}
		wg.Go(func() {
			aerr := askMember(ctx, client, m.Address, identity, path, &answers[i])
			if aerr == nil {
				return
			}
			trouble := aerr.Error()
			var said memberError
			if errors.As(aerr, &said) && said.status == http.StatusNotFound {
				trouble = "its version does not count who asks"
			}
			answers[i] = gen.TopQueries{Members: []gen.TopQueriesMember{{
				Member: nullable.NewNullableWithValue(m.ID), Trouble: &trouble,
			}}}
		})
	}
	wg.Wait()
	return append([]gen.TopQueries{own}, answers...), nil
}

// sumTop adds the members' lists up, the member asked first, which every other
// one was asked on behalf of.
func sumTop(all []gen.TopQueries, limit int) gen.TopQueries {
	out := gen.TopQueries{Range: all[0].Range, From: all[0].From, To: all[0].To, Members: []gen.TopQueriesMember{}}
	for i := range all {
		a := &all[i]
		out.Total += a.Total
		out.Estimated = out.Estimated || a.Estimated
		out.Members = append(out.Members, a.Members...)
		for _, m := range a.Members {
			if m.From != nil && m.From.Before(out.From) {
				out.From = *m.From
			}
		}
	}
	slices.SortFunc(out.Members, func(a, b gen.TopQueriesMember) int {
		return cmp.Compare(orEmpty(a.Member), orEmpty(b.Member))
	})
	counts := func(list func(*gen.TopQueries) []gen.QueryCount) []gen.QueryCount {
		return summed(all, limit, list,
			func(c *gen.QueryCount) (string, *int) { return c.Value, &c.Count })
	}
	out.Outcomes = counts(func(t *gen.TopQueries) []gen.QueryCount { return t.Outcomes })
	out.Clients = counts(func(t *gen.TopQueries) []gen.QueryCount { return t.Clients })
	out.Names = counts(func(t *gen.TopQueries) []gen.QueryCount { return t.Names })
	out.Zones = summed(all, limit, func(t *gen.TopQueries) []gen.ZoneQueryCount { return t.Zones },
		func(c *gen.ZoneQueryCount) (string, *int) { return orEmpty(c.Zone), &c.Count })
	out.Flows = summed(all, limit, func(t *gen.TopQueries) []gen.QueryFlow { return t.Flows },
		func(f *gen.QueryFlow) (traffic.Flow, *int) {
			return traffic.Flow{Client: f.Client, Zone: orEmpty(f.Zone), Type: f.Type, Outcome: f.Outcome}, &f.Count
		})
	return out
}

// summed is one list added up over the members, the largest first. of says
// what an entry is about and where its count is.
func summed[E any, K comparable](
	all []gen.TopQueries, limit int, list func(*gen.TopQueries) []E, of func(*E) (K, *int),
) []E {
	at := map[K]int{}
	out := []E{}
	for i := range all {
		for _, e := range list(&all[i]) {
			key, n := of(&e)
			if j, ok := at[key]; ok {
				_, sum := of(&out[j])
				*sum += *n
				continue
			}
			at[key] = len(out)
			out = append(out, e)
		}
	}
	slices.SortStableFunc(out, func(a, b E) int {
		_, na := of(&a)
		_, nb := of(&b)
		return cmp.Compare(*nb, *na)
	})
	return out[:min(len(out), limit)]
}

// topQueries is one member's lists as the API writes them.
func topQueries(rng traffic.Range, member nullable.Nullable[string], top *traffic.Top) gen.TopQueries {
	out := gen.TopQueries{
		Range: gen.TopQueriesRange(rng), From: top.From, To: top.To,
		Total: top.Total, Estimated: top.Estimated,
		Outcomes: queryCounts(top.Outcomes), Clients: queryCounts(top.Clients), Names: queryCounts(top.Names),
		Zones:   make([]gen.ZoneQueryCount, len(top.Zones)),
		Flows:   make([]gen.QueryFlow, len(top.Flows)),
		Members: []gen.TopQueriesMember{{Member: member, Total: top.Total, From: &top.From}},
	}
	for i, c := range top.Zones {
		out.Zones[i] = gen.ZoneQueryCount{Zone: zoneOrNull(c.Key), Count: c.N}
	}
	for i, c := range top.Flows {
		out.Flows[i] = gen.QueryFlow{
			Client: c.Key.Client, Zone: zoneOrNull(c.Key.Zone), Type: c.Key.Type, Outcome: c.Key.Outcome, Count: c.N,
		}
	}
	return out
}

func queryCounts(list []traffic.Count[string]) []gen.QueryCount {
	out := make([]gen.QueryCount, len(list))
	for i, c := range list {
		out[i] = gen.QueryCount{Value: c.Key, Count: c.N}
	}
	return out
}

func zoneOrNull(apex string) nullable.Nullable[string] {
	if apex == "" {
		return nullable.NewNullNullable[string]()
	}
	return nullable.NewNullableWithValue(apex)
}

// orEmpty is a nullable string with null read as empty.
func orEmpty(v nullable.Nullable[string]) string {
	s, err := v.Get()
	if err != nil {
		return ""
	}
	return s
}
