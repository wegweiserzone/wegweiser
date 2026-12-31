package cli

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"

	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/cli/output"
)

func newFindingsCommand(opts *options) *cobra.Command {
	f := clientFlags{opts: opts}
	var since string

	cmd := &cobra.Command{
		Use:   "findings",
		Short: "List what the servers found wrong",
		Long: "List what each member found unusual in its own trends, newest first: a\n" +
			"certificate close to expiring, a disk running full, secondaries behind or\n" +
			"not answering, DNS under load or dropping queries, failing API requests, a\n" +
			"member that has not heard from its leader for half a second or more, and\n" +
			"values far from the member's own last hour. A finding still open says\n" +
			"\"still\" where it would say when it ended.\n\n" +
			"In a cluster the member --server names asks every other one, and lists one\n" +
			"that does not answer as a finding of its own. --since reaches back up to\n" +
			"800 days for the findings that have ended; open ones are always listed.",
		Args: usageArgs(cobra.NoArgs),
		Example: "  weg findings\n" +
			"  weg findings --since 72h\n" +
			"  weg findings --since 2026-12-01 --output json",

		RunE: func(c *cobra.Command, _ []string) error {
			from, err := parseSince(since, time.Now())
			if err != nil {
				return usageError{fmt.Errorf("--since: %w", err)}
			}
			return runFindings(c.Context(), opts, &f, from)
		},
	}
	f.register(cmd)
	cmd.Flags().StringVar(&since, "since", "24h", "how far back: a duration such as 72h, or a date or time")
	return cmd
}

// parseSince reads --since as a duration back from now, or as the moment
// itself in the forms `weg history` takes.
func parseSince(s string, now time.Time) (time.Time, error) {
	if d, err := time.ParseDuration(s); err == nil {
		if d <= 0 {
			return time.Time{}, fmt.Errorf("%q does not reach back", s)
		}
		return now.Add(-d), nil
	}
	return parseWhen(s)
}

func runFindings(ctx context.Context, opts *options, f *clientFlags, since time.Time) error {
	client, err := f.client()
	if err != nil {
		return err
	}
	resp, err := client.GetFindingsWithResponse(ctx, &gen.GetFindingsParams{Since: &since})
	if err != nil {
		return err
	}
	if resp.JSON200 == nil {
		return apiError(resp.HTTPResponse.StatusCode, resp.Body)
	}
	got := resp.JSON200

	p := opts.Printer()
	return p.Print(got, func(w io.Writer) error {
		if len(got.Findings) == 0 {
			_, werr := fmt.Fprintf(w, "Nothing unusual since %s.\n", since.Local().Format("2006-01-02 15:04"))
			return werr
		}
		// A single server names no member, and has no column for one.
		members := false
		for i := range got.Findings {
			members = members || !got.Findings[i].Member.IsNull()
		}
		titles := []string{"SEVERITY", "STARTED", "ENDED", "SUMMARY"}
		if members {
			titles = append([]string{"MEMBER"}, titles...)
		}
		t := newTable(w, titles...)
		for i := range got.Findings {
			fd := &got.Findings[i]
			ended := "still"
			if at, gerr := fd.Ended.Get(); gerr == nil {
				ended = at.Local().Format("2006-01-02 15:04")
			}
			cells := []string{
				p.Paint(severityColour(fd.Severity), string(fd.Severity)),
				fd.Started.Local().Format("2006-01-02 15:04"), ended, fd.Summary,
			}
			if members {
				m := "—"
				if v, gerr := fd.Member.Get(); gerr == nil {
					m = v
				}
				cells = append([]string{m}, cells...)
			}
			t.row(cells...)
		}
		return t.flush()
	})
}

func severityColour(s gen.ServerFindingSeverity) output.Color {
	if s == gen.ServerFindingSeverityCrit {
		return output.ColorRed
	}
	return output.ColorYellow
}
