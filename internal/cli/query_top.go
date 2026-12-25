package cli

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/traffic"
)

func newQueryTopCommand(opts *options, f *clientFlags) *cobra.Command {
	var rng string
	var limit int

	ranges := make([]string, len(traffic.Ranges))
	for i, r := range traffic.Ranges {
		ranges[i] = string(r)
	}

	cmd := &cobra.Command{
		Use:   "top",
		Short: "List who asked for what most, over the last day at most",
		Long: "List the clients, the zones and the names asked for most, how the queries\n" +
			"ended, and who asked for what.\n\n" +
			"In a cluster these are the queries of every member together. Each member\n" +
			"keeps its lists for a day and in memory alone, so one that restarted\n" +
			"counts from then. Past two thousand queries a second a member counts a\n" +
			"share of them and scales it up; the total stays exact, and the first line\n" +
			"says that the rest is estimated.",
		Example: strings.Join([]string{
			"  weg query top",
			"  weg query top --range 15m --limit 25",
			"  weg query top --range 24h --output json | jq -r '.clients[].value'",
		}, "\n"),
		Args: usageArgs(cobra.NoArgs),
		RunE: func(c *cobra.Command, _ []string) error {
			if !slices.Contains(ranges, rng) {
				return usageError{fmt.Errorf("%q is not a range; they are %s", rng, strings.Join(ranges, ", "))}
			}
			if limit < 1 || limit > traffic.MaxLimit {
				return usageError{fmt.Errorf("--limit is between 1 and %d", traffic.MaxLimit)}
			}
			return runQueryTop(c.Context(), opts, f, gen.GetTopQueriesParamsRange(rng), limit)
		},
	}
	cmd.Flags().StringVar(&rng, "range", "1h", "how far back: "+strings.Join(ranges, ", "))
	cmd.Flags().IntVar(&limit, "limit", 10, "the most entries a list has")
	registerFlagCompletion(cmd, "range", completeStatic(ranges...))
	return cmd
}

func runQueryTop(
	ctx context.Context, opts *options, f *clientFlags, rng gen.GetTopQueriesParamsRange, limit int,
) error {
	client, err := f.client()
	if err != nil {
		return err
	}
	resp, err := client.GetTopQueriesWithResponse(ctx, &gen.GetTopQueriesParams{Range: &rng, Limit: &limit})
	if err != nil {
		return err
	}
	if resp.JSON200 == nil {
		return apiError(resp.HTTPResponse.StatusCode, resp.Body)
	}
	got := resp.JSON200
	return opts.Printer().Print(got, func(w io.Writer) error { return writeTop(w, got) })
}

// writeTop writes the lists one under the other, each with its own columns.
func writeTop(w io.Writer, got *gen.TopQueries) error {
	estimated := ""
	if got.Estimated {
		estimated = ", the lists estimated from a share of them"
	}
	const layout = "2006-01-02 15:04"
	if _, err := fmt.Fprintf(w, "%s queries from %s to %s%s\n", grouped(int64(got.Total)),
		got.From.Local().Format(layout), got.To.Local().Format(layout), estimated); err != nil {
		return err
	}
	for _, m := range got.Members {
		if m.Trouble == nil {
			continue
		}
		if _, err := fmt.Fprintf(w, "Without %s: %s\n", m.Member.MustGet(), *m.Trouble); err != nil {
			return err
		}
	}
	if got.Total == 0 {
		return nil
	}

	list := func(rows int, cells func(int) ([]string, int), titles ...string) error {
		if rows == 0 {
			return nil
		}
		if _, err := fmt.Fprintln(w); err != nil {
			return err
		}
		t := newTable(w, append(titles, "QUERIES", "SHARE")...)
		for i := range rows {
			row, n := cells(i)
			t.row(append(row, grouped(int64(n)), share(n, got.Total))...)
		}
		return t.flush()
	}
	counts := func(title string, of []gen.QueryCount) error {
		return list(len(of), func(i int) ([]string, int) { return []string{of[i].Value}, of[i].Count }, title)
	}
	if err := counts("RESULT", got.Outcomes); err != nil {
		return err
	}
	if err := counts("CLIENT", got.Clients); err != nil {
		return err
	}
	if err := list(len(got.Zones), func(i int) ([]string, int) {
		return []string{zoneAsked(got.Zones[i].Zone.Get())}, got.Zones[i].Count
	}, "ZONE"); err != nil {
		return err
	}
	if err := counts("NAME", got.Names); err != nil {
		return err
	}
	return list(len(got.Flows), func(i int) ([]string, int) {
		f := &got.Flows[i]
		return []string{f.Client, zoneAsked(f.Zone.Get()), f.Type, f.Outcome}, f.Count
	}, "CLIENT", "ZONE", "TYPE", "RESULT")
}

// zoneAsked is a zone in a list, where there may be none.
func zoneAsked(apex string, none error) string {
	if none != nil {
		return "(no zone here)"
	}
	return apex
}

// share is how much of the total a count is.
func share(n, total int) string {
	s := float64(n) / float64(total) * 100
	if s < 0.1 {
		return "<0.1%"
	}
	return fmt.Sprintf("%.1f%%", s)
}
