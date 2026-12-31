package cli

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/trends"
)

// reportRanges is every range a report has.
var reportRanges = []string{"7d", "30d", "1y"}

// zonesShown is how many zones a report lists in a terminal.
const zonesShown = 10

func newReportCommand(opts *options) *cobra.Command {
	f := clientFlags{opts: opts}
	var rng string

	cmd := &cobra.Command{
		Use:   "report",
		Short: "Report on the last 7, 30 or 365 days",
		Long: "Report on the last whole days, beside as many before them: how much was\n" +
			"asked and how it was answered, the zones asked for most, what went wrong\n" +
			"and for how long, who changed how much, and how each member got through it.\n\n" +
			"The days are those of UTC and today is not one of them, so a report reads\n" +
			"the same all day. In a cluster it is the sum over every member. BEFORE is\n" +
			"left out where one of those days was not recorded, and for a year, because\n" +
			"days are kept for 400.\n\n" +
			"Nothing is sent anywhere. A cron job can mail what this prints.",
		Args: usageArgs(cobra.NoArgs),
		Example: "  weg report\n" +
			"  weg report --range 30d\n" +
			"  weg report --range 30d | mail -s \"DNS last month\" ops@example.com\n" +
			"  weg report --range 1y --output json",

		RunE: func(c *cobra.Command, _ []string) error {
			if !slices.Contains(reportRanges, rng) {
				return usageError{fmt.Errorf("%q is not a range; they are %s", rng, strings.Join(reportRanges, ", "))}
			}
			return runReport(c.Context(), opts, &f, gen.GetReportParamsRange(rng))
		},
	}
	f.register(cmd)
	cmd.Flags().StringVar(&rng, "range", "7d", "how many days: "+strings.Join(reportRanges, ", "))
	registerFlagCompletion(cmd, "range", completeStatic(reportRanges...))
	return cmd
}

func runReport(ctx context.Context, opts *options, f *clientFlags, rng gen.GetReportParamsRange) error {
	client, err := f.client()
	if err != nil {
		return err
	}
	resp, err := client.GetReportWithResponse(ctx, &gen.GetReportParams{Range: &rng})
	if err != nil {
		return err
	}
	if resp.JSON200 == nil {
		return apiError(resp.HTTPResponse.StatusCode, resp.Body)
	}
	got := resp.JSON200
	return opts.Printer().Print(got, func(w io.Writer) error { return writeReport(w, got) })
}

// writeReport writes what the days added up to, and under it a table for each
// part that has anything in it.
func writeReport(w io.Writer, r *gen.Report) error {
	last := r.To.AddDate(0, 0, -1)
	head := fmt.Sprintf("%s to %s, whole days of UTC\n", r.From.UTC().Format("2 Jan 2006"), last.UTC().Format("2 Jan 2006"))
	for _, m := range r.Members {
		if m.Trouble != nil {
			head += fmt.Sprintf("Without %s: %s\n", m.Member.MustGet(), *m.Trouble)
		}
	}
	recorded := 0
	for _, d := range r.Period.Days {
		if d.Recorded > 0 {
			recorded++
		}
	}
	switch recorded {
	case 0:
		next := r.To.AddDate(0, 0, 1).Local().Format("2006-01-02 15:04")
		_, err := fmt.Fprintf(w, "%sNone of them was recorded. The first report is there at %s.\n", head, next)
		return err
	case len(r.Period.Days):
	default:
		head += fmt.Sprintf("Recorded on %d of %d days\n", recorded, len(r.Period.Days))
	}
	if _, err := fmt.Fprintln(w, head); err != nil {
		return err
	}

	if err := writeReportSums(w, r); err != nil {
		return err
	}
	if err := writeReportZones(w, r); err != nil {
		return err
	}
	if err := writeReportFindings(w, r.Findings); err != nil {
		return err
	}
	for _, by := range []struct {
		title string
		list  []gen.ReportCount
	}{{"CHANGED BY", r.Changes.Actors}, {"CHANGED IN", r.Changes.Zones}} {
		if err := listed(w, len(by.list), func(t *table, i int) {
			t.row(by.list[i].Value, grouped(int64(by.list[i].Count)))
		}, by.title, "CHANGES"); err != nil {
			return err
		}
	}
	return writeReportMembers(w, r.Members)
}

// listed writes a table under an empty line, and nothing where it has no rows.
func listed(w io.Writer, rows int, row func(t *table, i int), titles ...string) error {
	if rows == 0 {
		return nil
	}
	if _, err := fmt.Fprintln(w); err != nil {
		return err
	}
	t := newTable(w, titles...)
	for i := range rows {
		row(t, i)
	}
	return t.flush()
}

// writeReportSums writes the numbers of the period, beside those before it
// where there is something to compare with.
func writeReportSums(w io.Writer, r *gen.Report) error {
	now, was := &r.Period, r.Before
	titles := []string{"", "LAST " + strings.ToUpper(string(r.Range))}
	if was != nil {
		titles = append(titles, "BEFORE", "CHANGE")
	}
	t := newTable(w, titles...)
	// line writes one number as say puts it, and the change where it counts
	// something.
	line := func(name string, say func(*gen.ReportPeriod) string, count func(*gen.ReportPeriod) int) {
		cells := []string{name, say(now)}
		if was != nil {
			change := ""
			if count != nil {
				change = changed(count(now), count(was))
			}
			cells = append(cells, say(was), change)
		}
		t.row(cells...)
	}
	counted := func(name string, count func(*gen.ReportPeriod) int) {
		line(name, func(p *gen.ReportPeriod) string { return grouped(int64(count(p))) }, count)
	}
	answered := func(name string, count func(*gen.ReportPeriod) int) {
		line(name, func(p *gen.ReportPeriod) string {
			if count(p) == 0 {
				return "none"
			}
			return share(count(p), p.Queries)
		}, nil)
	}
	timed := func(name string, of func(*gen.ReportPeriod) *gen.ReportLatency) {
		line(name, func(p *gen.ReportPeriod) string {
			if l := of(p); l != nil {
				return trends.Millis(l.P50) + ", " + trends.Millis(l.P99)
			}
			return "—"
		}, nil)
	}

	counted("DNS queries", func(p *gen.ReportPeriod) int { return p.Queries })
	answered("  NXDOMAIN", func(p *gen.ReportPeriod) int { return p.Nxdomain })
	answered("  REFUSED", func(p *gen.ReportPeriod) int { return p.Refused })
	answered("  SERVFAIL", func(p *gen.ReportPeriod) int { return p.Servfail })
	counted("  dropped", func(p *gen.ReportPeriod) int { return p.Dropped })
	timed("  median, p99", func(p *gen.ReportPeriod) *gen.ReportLatency { return p.DnsLatency })
	counted("API requests", func(p *gen.ReportPeriod) int { return p.Requests })
	counted("  failed", func(p *gen.ReportPeriod) int { return p.Failed })
	counted("  sign-ins refused", func(p *gen.ReportPeriod) int { return p.SignInsRefused })
	timed("  median, p99", func(p *gen.ReportPeriod) *gen.ReportLatency { return p.ApiLatency })
	counted("Writes", func(p *gen.ReportPeriod) int { return p.Writes })
	timed("  median, p99", func(p *gen.ReportPeriod) *gen.ReportLatency { return p.WriteLatency })
	line("Findings", func(p *gen.ReportPeriod) string {
		if p.Findings == 0 {
			return "none"
		}
		return fmt.Sprintf("%d, %s in all", p.Findings, lasted(p.FindingSeconds))
	}, nil)

	made := []string{"Changes made", grouped(int64(r.Changes.Made))}
	if was != nil {
		made = append(made, grouped(int64(r.Changes.Before)), changed(r.Changes.Made, r.Changes.Before))
	}
	t.row(made...)
	return t.flush()
}

func writeReportZones(w io.Writer, r *gen.Report) error {
	titles := []string{"ZONE", "QUERIES", "SHARE"}
	before := map[string]int{}
	if r.Before != nil {
		titles = append(titles, "BEFORE")
		for _, z := range r.Before.Zones {
			before[zoneAsked(z.Zone.Get())] = z.Count
		}
	}
	zones := r.Period.Zones
	return listed(w, min(len(zones), zonesShown), func(t *table, i int) {
		name, n := zoneAsked(zones[i].Zone.Get()), zones[i].Count
		cells := []string{name, grouped(int64(n)), share(n, r.Period.Queries+r.Period.Dropped)}
		if r.Before != nil {
			was := "—"
			if n, known := before[name]; known {
				was = grouped(int64(n))
			}
			cells = append(cells, was)
		}
		t.row(cells...)
	}, titles...)
}

func writeReportFindings(w io.Writer, found []gen.ReportFinding) error {
	titles := []string{"SEVERITY", "TIMES", "LASTED", "LAST STARTED", "THE LONGEST"}
	members := slices.ContainsFunc(found, func(f gen.ReportFinding) bool { return !f.Member.IsNull() })
	if members {
		titles = append([]string{"MEMBER"}, titles...)
	}
	return listed(w, len(found), func(t *table, i int) {
		f := &found[i]
		cells := []string{
			string(f.Severity), grouped(int64(f.Times)), lasted(f.Seconds),
			f.Last.Local().Format("2006-01-02 15:04"), f.Summary,
		}
		if members {
			cells = append([]string{orDash(f.Member)}, cells...)
		}
		t.row(cells...)
	}, titles...)
}

func writeReportMembers(w io.Writer, all []gen.ReportMember) error {
	there := slices.DeleteFunc(slices.Clone(all), func(m gen.ReportMember) bool { return m.Trouble != nil })
	return listed(w, len(there), func(t *table, i int) {
		m := &there[i]
		name, err := m.Member.Get()
		if err != nil {
			name = "this server"
		}
		peak := "—"
		if m.Peak != nil && m.PeakDay != nil {
			peak = trends.Format(*m.Peak, "/s") + "/s on " + m.PeakDay.Format("2 Jan")
		}
		size := func(s *gen.ReportSpan) string {
			if s == nil {
				return "—"
			}
			return trends.Format(s.First, "B") + " → " + trends.Format(s.Last, "B")
		}
		t.row(name, trends.Format(m.Recorded, "%")+"%", grouped(int64(m.Queries)), peak,
			withUnit(m.Cpu, "%"), withUnit(m.Memory, "B"), size(m.Database), size(m.Free))
	}, "MEMBER", "RECORDED", "QUERIES", "BUSIEST", "CPU AT MOST", "MEMORY AT MOST", "DATABASE", "DISK FREE")
}

// withUnit is a value that may not have been recorded.
func withUnit(v *float64, unit string) string {
	if v == nil {
		return "—"
	}
	if unit == "%" {
		return trends.Format(*v, unit) + unit
	}
	return trends.Format(*v, unit)
}

// changed is how much more there was of something than before, or less.
func changed(now, before int) string {
	if now == before {
		return "same"
	}
	if before == 0 {
		return "—"
	}
	if times := float64(now) / float64(before); times >= 10 {
		return fmt.Sprintf("%.0f×", times)
	}
	if by := (float64(now)/float64(before) - 1) * 100; by >= 0.5 || by <= -0.5 {
		return fmt.Sprintf("%+.0f%%", by)
	}
	return "same"
}

// lasted is a time added up, to the minute.
func lasted(seconds int) string {
	d := time.Duration(seconds) * time.Second
	switch minutes := int(d.Minutes()); {
	case minutes < 1:
		return "under a minute"
	case minutes < 60:
		return fmt.Sprintf("%d min", minutes)
	case minutes < 24*60:
		return fmt.Sprintf("%d h %d min", minutes/60, minutes%60)
	default:
		return fmt.Sprintf("%d d %d h", minutes/(24*60), minutes/60%24)
	}
}
