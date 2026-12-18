package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/oapi-codegen/nullable"

	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/suggest"
	"github.com/wegweiserzone/wegweiser/internal/trends"
)

// GetTrends answers with one range of what this member measured (D59).
func (s *Server) GetTrends(
	_ context.Context, req gen.GetTrendsRequestObject,
) (gen.GetTrendsResponseObject, error) {
	if s.trends == nil {
		return nil, &apiError{
			status: http.StatusNotFound,
			kind:   typeNotFound,
			title:  "Not found",
			detail: "this server keeps no trends",
		}
	}
	rng := trends.Hour
	if req.Params.Range != nil {
		rng = trends.Range(*req.Params.Range)
	}
	var names []string
	if req.Params.Series != nil {
		names = *req.Params.Series
		for _, name := range names {
			if _, ok := trends.Lookup(name); !ok {
				return nil, badRequest("%q is not a signal%s", name, suggest.DidYouMean(name, trends.Names()))
			}
		}
	}

	v, err := s.trends.View(s.now(), rng, names)
	if errors.Is(err, trends.ErrUnknownRange) {
		return nil, badRequest("%v", err)
	}
	if err != nil {
		return nil, internal(err)
	}

	out := gen.GetTrends200JSONResponse{
		Range:  gen.TrendsRange(v.Range),
		Step:   int(v.Step.Seconds()),
		From:   v.From,
		To:     v.To,
		Series: make([]gen.TrendSeries, len(v.Series)),
	}
	for i, series := range v.Series {
		ts := gen.TrendSeries{
			Name: series.Name, Unit: series.Unit, Peak: series.Peak,
			Avg: make([]nullable.Nullable[float64], len(series.Samples)),
			Max: make([]nullable.Nullable[float64], len(series.Samples)),
		}
		for j, sample := range series.Samples {
			ts.Avg[j] = valueOrNull(sample.Avg)
			ts.Max[j] = valueOrNull(sample.Max)
		}
		out.Series[i] = ts
	}
	return out, nil
}

func valueOrNull(v *float64) nullable.Nullable[float64] {
	if v == nil {
		return nullable.NewNullNullable[float64]()
	}
	return nullable.NewNullableWithValue(*v)
}
