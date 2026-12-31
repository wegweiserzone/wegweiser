package cli

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/oapi-codegen/nullable"
	"github.com/spf13/cobra"

	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/trends"
)

// trendsShown is one range of a server's trends, summed up per signal.
type trendsShown struct {
	Range   string     `json:"range"`
	From    time.Time  `json:"from"`
	To      time.Time  `json:"to"`
	Step    int        `json:"step"`
	Signals []trendRow `json:"signals"`
}

// trendRow is one signal over the range. A nil value is one the range holds
// nothing for.
type trendRow struct {
	Name string   `json:"name"`
	Unit string   `json:"unit"`
	Min  *float64 `json:"min"`
	Avg  *float64 `json:"avg"`
	Max  *float64 `json:"max"`
	Last *float64 `json:"last"`
}

func newTrendsCommand(opts *options) *cobra.Command {
	f := clientFlags{opts: opts}
	var rng string

	ranges := make([]string, len(trends.Ranges))
	for i, r := range trends.Ranges {
		ranges[i] = string(r)
	}

	cmd := &cobra.Command{
		Use:   "trends [SIGNAL...]",
		Short: "Print what a server did over the last hour, day, week, month or year",
		Long: "Print what the server measured over a range, one line per signal: the\n" +
			"lowest and the mean of its steps, the highest value any step saw, and\n" +
			"the latest. Without a SIGNAL, every one.\n\n" +
			"Each member keeps its own trends, so this is the member --server names.\n" +
			"The mean of a share weighs each step by the answers in it. A latency\n" +
			"quantile has no mean, because the mean of quantiles is not a quantile. A\n" +
			"dash is a range that holds nothing for that signal.",
		Args: usageArgs(cobra.ArbitraryArgs),
		Example: "  weg trends\n" +
			"  weg trends dns.queries dns.p99 --range 1d\n" +
			"  weg trends api.401 --range 7d --output json",

		RunE: func(c *cobra.Command, args []string) error {
			if !slices.Contains(ranges, rng) {
				return usageError{fmt.Errorf("%q is not a range; they are %s", rng, strings.Join(ranges, ", "))}
			}
			return runTrends(c.Context(), opts, &f, gen.GetTrendsParamsRange(rng), args)
		},
		ValidArgsFunction: func(_ *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
			return trends.Names(), cobra.ShellCompDirectiveNoFileComp
		},
	}
	f.register(cmd)
	cmd.Flags().StringVar(&rng, "range", string(trends.Hour), "how far back: "+strings.Join(ranges, ", "))
	registerFlagCompletion(cmd, "range", completeStatic(ranges...))
	return cmd
}

func runTrends(ctx context.Context, opts *options, f *clientFlags, rng gen.GetTrendsParamsRange, names []string) error {
	client, err := f.client()
	if err != nil {
		return err
	}
	params := gen.GetTrendsParams{Range: &rng}
	if len(names) > 0 {
		asked := slices.Clone(names)
		for _, name := range names {
			if s, _ := trends.Lookup(name); s.Of != "" && !slices.Contains(asked, s.Of) {
				asked = append(asked, s.Of)
			}
		}
		params.Series = &asked
	}
	resp, err := client.GetTrendsWithResponse(ctx, &params)
	if err != nil {
		return err
	}
	if resp.JSON200 == nil {
		return apiError(resp.HTTPResponse.StatusCode, resp.Body)
	}
	got := resp.JSON200

	shown := trendsShown{Range: string(got.Range), From: got.From, To: got.To, Step: got.Step}
	series := make(map[string]gen.TrendSeries, len(got.Series))
	for _, s := range got.Series {
		series[s.Name] = s
	}
	for _, s := range got.Series {
		if len(names) == 0 || slices.Contains(names, s.Name) {
			signal, _ := trends.Lookup(s.Name)
			shown.Signals = append(shown.Signals, summariseTrend(s, series[signal.Of].Avg))
		}
	}

	p := opts.Printer()
	return p.Print(shown, func(w io.Writer) error {
		if _, werr := fmt.Fprintf(w, "%s to %s, a value every %s\n\n",
			shown.From.Local().Format("2006-01-02 15:04"), shown.To.Local().Format("2006-01-02 15:04"),
			time.Duration(shown.Step)*time.Second); werr != nil {
			return werr
		}
		t := newTable(w, "SIGNAL", "UNIT", "MIN", "AVG", "MAX", "LAST")
		for _, r := range shown.Signals {
			t.row(r.Name, r.Unit, trendValue(r.Min, r.Unit), trendValue(r.Avg, r.Unit),
				trendValue(r.Max, r.Unit), trendValue(r.Last, r.Unit))
		}
		return t.flush()
	})
}

// summariseTrend reads one series as four numbers. A quantile is read by its
// highest values, which is all a step keeps of it. Each step weighs what of
// counts in it where the series is a share of that, and the same otherwise.
func summariseTrend(s gen.TrendSeries, of []nullable.Nullable[float64]) trendRow {
	row := trendRow{Name: s.Name, Unit: s.Unit}
	values := s.Avg
	if s.Peak {
		values = s.Max
	}
	var sum, weight float64
	for i, nv := range values {
		v, err := nv.Get()
		if err != nil {
			continue
		}
		if row.Min == nil || v < *row.Min {
			row.Min = &v
		}
		row.Last = &v
		w := 1.0
		if i < len(of) {
			if n, nerr := of[i].Get(); nerr == nil && n > 0 {
				w = n
			}
		}
		sum += v * w
		weight += w
	}
	if weight > 0 && !s.Peak {
		mean := sum / weight
		row.Avg = &mean
	}
	for _, nv := range s.Max {
		if v, err := nv.Get(); err == nil && (row.Max == nil || v > *row.Max) {
			row.Max = &v
		}
	}
	return row
}

// trendValue is a number as a person reads it in a table, or a dash for a range
// that holds nothing for it.
func trendValue(v *float64, unit string) string {
	if v == nil {
		return "—"
	}
	return trends.Format(*v, unit)
}
