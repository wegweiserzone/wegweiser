package cli

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oapi-codegen/nullable"
	"github.com/spf13/cobra"

	"github.com/wegweiserzone/wegweiser/internal/activity"
	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/traffic"
	"github.com/wegweiserzone/wegweiser/internal/trends"
)

// newAPICommand groups everything about the API itself.
func newAPICommand(opts *options) *cobra.Command {
	f := clientFlags{opts: opts}

	cmd := &cobra.Command{
		Use:     "api",
		Short:   "See who calls the server's API, and how it goes",
		Long:    "See who calls the server's API: which routes, from which programs, how long\nthey take, and where sign-ins fail.",
		Args:    usageArgs(cobra.NoArgs),
		Example: "  weg api top",
		RunE:    func(c *cobra.Command, _ []string) error { return c.Help() },
	}
	f.register(cmd)

	cmd.AddCommand(newAPITopCommand(opts, &f))
	return cmd
}

func newAPITopCommand(opts *options, f *clientFlags) *cobra.Command {
	var rng string
	var limit int

	ranges := make([]string, len(traffic.Ranges))
	for i, r := range traffic.Ranges {
		ranges[i] = string(r)
	}

	cmd := &cobra.Command{
		Use:   "top",
		Short: "List who called the API most, over the last day at most",
		Long: "List the routes and the callers with the most requests, the slowest\n" +
			"requests, the last that failed, and the addresses that failed to sign in.\n" +
			"Of a slow write it says what most of the time went on: waiting in line for the\n" +
			"writes before it, the cluster's log, or the change itself.\n\n" +
			"In a cluster these are the requests of every member together. Each member\n" +
			"keeps its lists for a day and in memory alone, so one that restarted\n" +
			"counts from then. Needs a token with the admin scope.",
		Example: strings.Join([]string{
			"  weg api top",
			"  weg api top --range 15m --limit 25",
			"  weg api top --range 24h --output json | jq -r '.addresses[].address'",
		}, "\n"),
		Args: usageArgs(cobra.NoArgs),
		RunE: func(c *cobra.Command, _ []string) error {
			if !slices.Contains(ranges, rng) {
				return usageError{fmt.Errorf("%q is not a range; they are %s", rng, strings.Join(ranges, ", "))}
			}
			if limit < 1 || limit > activity.MaxLimit {
				return usageError{fmt.Errorf("--limit is between 1 and %d", activity.MaxLimit)}
			}
			return runAPITop(c.Context(), opts, f, gen.GetTopRequestsParamsRange(rng), limit)
		},
	}
	cmd.Flags().StringVar(&rng, "range", "1h", "how far back: "+strings.Join(ranges, ", "))
	cmd.Flags().IntVar(&limit, "limit", 10, "the most entries a list has")
	registerFlagCompletion(cmd, "range", completeStatic(ranges...))
	return cmd
}

func runAPITop(
	ctx context.Context, opts *options, f *clientFlags, rng gen.GetTopRequestsParamsRange, limit int,
) error {
	client, err := f.client()
	if err != nil {
		return err
	}
	resp, err := client.GetTopRequestsWithResponse(ctx, &gen.GetTopRequestsParams{Range: &rng, Limit: &limit})
	if err != nil {
		return err
	}
	if resp.JSON200 == nil {
		return apiError(resp.HTTPResponse.StatusCode, resp.Body)
	}
	got := resp.JSON200
	return opts.Printer().Print(got, func(w io.Writer) error { return writeRequests(w, got) })
}

// writeRequests writes the lists one under the other, each with its own columns.
func writeRequests(w io.Writer, got *gen.TopRequests) error {
	const layout = "2006-01-02 15:04"
	if _, err := fmt.Fprintf(w, "%s requests from %s to %s, %s refused, %s failed\n", grouped(int64(got.Total)),
		got.From.Local().Format(layout), got.To.Local().Format(layout),
		grouped(int64(got.Refused)), grouped(int64(got.Failed))); err != nil {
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

	list := func(rows int, cells func(int) []string, titles ...string) error {
		if rows == 0 {
			return nil
		}
		if _, err := fmt.Fprintln(w); err != nil {
			return err
		}
		t := newTable(w, titles...)
		for i := range rows {
			t.row(cells(i)...)
		}
		return t.flush()
	}
	number := func(n int) string { return grouped(int64(n)) }

	if err := list(len(got.Routes), func(i int) []string {
		r := &got.Routes[i]
		mean, slowest := "-", "-"
		if r.Timed > 0 {
			mean, slowest = trends.Millis(r.MeanMs), trends.Millis(r.SlowestMs)
		}
		return []string{r.Method + " " + r.Path, number(r.Count), number(r.Refused), number(r.Failed), mean, slowest}
	}, "ROUTE", "REQUESTS", "REFUSED", "FAILED", "MEAN", "SLOWEST"); err != nil {
		return err
	}
	if err := list(len(got.Callers), func(i int) []string {
		c := &got.Callers[i]
		return []string{callerName(c.Name), string(c.Via), number(c.Count), number(c.Refused), number(c.Failed)}
	}, "CALLER", "THROUGH", "REQUESTS", "REFUSED", "FAILED"); err != nil {
		return err
	}
	single := func(of []gen.ApiRequest, title string) error {
		return list(len(of), func(i int) []string {
			r := &of[i]
			return []string{
				r.At.Local().Format(time.DateTime), r.Method + " " + r.Path, callerName(r.Caller),
				strconv.Itoa(r.Status), trends.Millis(r.Ms), mostly(r.Spent), orDash(r.Member),
			}
		}, title, "ROUTE", "CALLER", "STATUS", "TOOK", "MOSTLY", "MEMBER")
	}
	if err := single(got.Slowest, "SLOWEST AT"); err != nil {
		return err
	}
	if err := single(got.Failures, "FAILED AT"); err != nil {
		return err
	}
	return list(len(got.Addresses), func(i int) []string {
		a := &got.Addresses[i]
		return []string{a.Address, number(a.Rejected), number(a.Blocked), a.Last.Local().Format(time.DateTime)}
	}, "FAILED SIGN-INS FROM", "REJECTED", "BLOCKED", "LAST")
}

// mostly is the largest part of a write's time, and what it went on.
func mostly(s *gen.WriteSpent) string {
	switch {
	case s == nil:
		return "-"
	case s.QueueMs >= max(s.LogMs, s.WorkMs):
		return trends.Millis(s.QueueMs) + " in line"
	case s.LogMs >= s.WorkMs:
		return trends.Millis(s.LogMs) + " cluster log"
	}
	return trends.Millis(s.WorkMs) + " the change"
}

// callerName is who made a request, where that is known.
func callerName(name nullable.Nullable[string]) string {
	if s, err := name.Get(); err == nil {
		return s
	}
	return "(no credential)"
}

func orDash(v nullable.Nullable[string]) string {
	if s, err := v.Get(); err == nil {
		return s
	}
	return "-"
}
