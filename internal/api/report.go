package api

import (
	"cmp"
	"context"
	"math"
	"net/http"
	"slices"
	"time"

	"github.com/oapi-codegen/nullable"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/findings"
	"github.com/wegweiserzone/wegweiser/internal/journal"
	"github.com/wegweiserzone/wegweiser/internal/metrics"
	"github.com/wegweiserzone/wegweiser/internal/store"
	"github.com/wegweiserzone/wegweiser/internal/trends"
)

const (
	aDay = 24 * time.Hour
	// reportZones is how many zones a report lists, and reportChanges how many
	// people and zones its changes do.
	reportZones   = 100
	reportChanges = 10
)

// reportDays is how many days each range reports on.
var reportDays = map[gen.GetReportParamsRange]int{
	gen.GetReportParamsRangeN7d: 7, gen.GetReportParamsRangeN30d: 30, gen.GetReportParamsRangeN1y: 365,
}

// GetReport answers with what this member did over a number of whole days, and
// in a cluster with the sum over every member, unless another member is the
// one asking (docs/decisions/d66-a-report-looks-back-over-whole-days.md).
func (s *Server) GetReport(
	ctx context.Context, req gen.GetReportRequestObject,
) (gen.GetReportResponseObject, error) {
	if s.trends == nil {
		return nil, &apiError{
			status: http.StatusNotFound,
			kind:   typeNotFound,
			title:  "Not found",
			detail: "this server keeps no trends, which a report is made from",
		}
	}
	rng := gen.GetReportParamsRangeN7d
	if req.Params.Range != nil {
		rng = *req.Params.Range
	}
	n, ok := reportDays[rng]
	if !ok {
		return nil, badRequest("%q is no range; they are 7d, 30d and 1y", rng)
	}

	now := s.now()
	to := now.UTC().Truncate(aDay)
	from := to.AddDate(0, 0, -n)
	report, err := s.ownReport(ctx, gen.ReportRange(rng), from, to, now)
	if err != nil {
		return nil, internal(err)
	}
	if ctx.Value(viaClusterPort{}) != nil {
		return gen.GetReport200JSONResponse(report), nil
	}
	if s.cluster != nil {
		theirs, aerr := askForLists(ctx, s, "/report?range="+string(rng), "its version makes no reports",
			func(member nullable.Nullable[string], trouble *string) gen.Report {
				return gen.Report{Members: []gen.ReportMember{{Member: member, Trouble: trouble}}}
			})
		if aerr != nil {
			return nil, aerr
		}
		addReports(&report, theirs)
	}
	if !wellRecorded(report.Before.Days) {
		report.Before = nil
	}
	if report.Changes, err = s.changesOver(ctx, from, to); err != nil {
		return nil, internal(err)
	}
	return gen.GetReport200JSONResponse(report), nil
}

// wellRecorded says whether enough was recorded of days to set others beside
// them. One nobody was there to count makes the others look busy, so fewer than
// one in thirty may be missing.
func wellRecorded(days []gen.ReportDay) bool {
	missing := 0
	for _, d := range days {
		if d.Recorded < int(aDay.Seconds()/2) {
			missing++
		}
	}
	return missing*30 < len(days)
}

// ownReport is what this member alone did from from on and before to, and in as
// many days before that. The changes are the cluster's and not part of it.
func (s *Server) ownReport(
	ctx context.Context, rng gen.ReportRange, from, to, now time.Time,
) (gen.Report, error) {
	earlier := from.Add(-to.Sub(from))
	days := s.trends.Days(from, to)
	before := periodOf(s.trends.Days(earlier, from))
	out := gen.Report{
		Range: rng, From: from, To: to, Period: periodOf(days), Before: &before, Findings: []gen.ReportFinding{},
	}
	member := nullable.NewNullNullable[string]()
	if s.cluster != nil {
		id, _ := s.cluster.Member()
		member = nullable.NewNullableWithValue(id)
	}

	if s.findings != nil {
		found, err := s.findings.Since(ctx, earlier)
		if err != nil {
			return out, err
		}
		out.Findings = findingsOver(member, found, from, to, now)
		for i := range out.Findings {
			out.Period.Findings += out.Findings[i].Times
			out.Period.FindingSeconds += out.Findings[i].Seconds
		}
		for _, f := range findingsOver(member, found, earlier, from, now) {
			before.Findings += f.Times
			before.FindingSeconds += f.Seconds
		}
	}

	m, err := s.memberOver(from, to, now)
	if err != nil {
		return out, err
	}
	m.Member, m.Queries = member, out.Period.Queries
	var recorded float64
	for i := range days {
		recorded += days[i].Seconds
	}
	m.Recorded = min(100, recorded/to.Sub(from).Seconds()*100)
	out.Members = []gen.ReportMember{m}
	return out, nil
}

// periodOf is what a member's days added up to.
func periodOf(days []trends.Total) gen.ReportPeriod {
	out := gen.ReportPeriod{Days: make([]gen.ReportDay, len(days)), Zones: []gen.ZoneQueryCount{}}
	var sum trends.Total
	for i := range days {
		sum.Add(&days[i])
		out.Days[i] = gen.ReportDay{
			Day:      openapi_types.Date{Time: days[i].Start},
			Queries:  int(days[i].Counts["dns.queries"]),
			Recorded: int(min(days[i].Seconds, aDay.Seconds())),
		}
	}
	for name, into := range map[string]*int{
		"dns.queries": &out.Queries, "dns.dropped": &out.Dropped, "dns.rcode.NXDOMAIN": &out.Nxdomain,
		"dns.rcode.REFUSED": &out.Refused, "dns.rcode.SERVFAIL": &out.Servfail,
		"api.requests": &out.Requests, "api.5xx": &out.Failed, "write.rate": &out.Writes,
	} {
		*into = int(sum.Counts[name])
	}
	out.SignInsRefused = int(sum.Counts["api.rejected"] + sum.Counts["api.blocked"])
	out.DnsLatency = latencyOf(sum.Times["dns.latency"])
	out.ApiLatency = latencyOf(sum.Times["api.latency"])
	out.WriteLatency = latencyOf(sum.Times["write.latency"])
	for apex, n := range sum.Zones {
		if q := int(math.Round(n)); q > 0 {
			out.Zones = append(out.Zones, gen.ZoneQueryCount{Zone: textOrNull(apex), Count: q})
		}
	}
	out.Zones = mostAsked(out.Zones)
	out.Estimated = sum.Estimated
	return out
}

// mostAsked is the zones in the order of a report, cut to as many as it lists.
func mostAsked(zones []gen.ZoneQueryCount) []gen.ZoneQueryCount {
	slices.SortFunc(zones, func(a, b gen.ZoneQueryCount) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(orEmpty(a.Zone), orEmpty(b.Zone)))
	})
	return zones[:min(len(zones), reportZones)]
}

// latencyOf is a histogram of seconds as a report writes it, in milliseconds.
func latencyOf(h metrics.Histogram) *gen.ReportLatency {
	in := metrics.Histogram{Bounds: make([]float64, len(h.Bounds)), Counts: h.Counts}
	for i, b := range h.Bounds {
		in.Bounds[i] = math.Round(b*1e6) / 1e3
	}
	return written(in)
}

// written is a histogram of milliseconds with its percentiles, and nil where
// it holds nothing.
func written(h metrics.Histogram) *gen.ReportLatency {
	median, ok := h.Quantile(0.5)
	if !ok {
		return nil
	}
	out := gen.ReportLatency{P50: median, Bounds: h.Bounds, Counts: make([]int, len(h.Counts))}
	out.P99, _ = h.Quantile(0.99)
	for i, n := range h.Counts {
		out.Counts[i] = int(min(n, math.MaxInt)) // #nosec G115 -- bounded on the line itself
	}
	return &out
}

func bucketsOf(l *gen.ReportLatency) metrics.Histogram {
	if l == nil {
		return metrics.Histogram{}
	}
	h := metrics.Histogram{Bounds: l.Bounds, Counts: make([]uint64, len(l.Counts))}
	for i, n := range l.Counts {
		h.Counts[i] = uint64(max(0, n))
	}
	return h
}

// findingsOver is what of found fell from from on and before to, one entry a
// rule, the critical first and then the longest.
func findingsOver(
	member nullable.Nullable[string], found []findings.Finding, from, to, now time.Time,
) []gen.ReportFinding {
	at, longest := map[string]int{}, map[string]time.Duration{}
	out := []gen.ReportFinding{}
	for i := range found {
		f := &found[i]
		ended := now
		if f.Ended != nil {
			ended = *f.Ended
		}
		if !f.Started.Before(to) || !ended.After(from) {
			continue
		}
		lasted := earliest(ended, to).Sub(latest(f.Started, from))
		j, seen := at[f.Rule]
		if !seen {
			j = len(out)
			at[f.Rule] = j
			out = append(out, gen.ReportFinding{Member: member, Rule: f.Rule, Severity: gen.ReportFindingSeverityWarn})
		}
		g := &out[j]
		g.Times++
		g.Seconds += int(lasted.Seconds())
		g.Last = latest(g.Last, f.Started)
		if f.Severity == string(gen.ReportFindingSeverityCrit) {
			g.Severity = gen.ReportFindingSeverityCrit
		}
		if g.Summary == "" || lasted > longest[f.Rule] {
			g.Summary, longest[f.Rule] = f.Summary, lasted
		}
	}
	worstFirst(out)
	return out
}

func worstFirst(all []gen.ReportFinding) {
	slices.SortFunc(all, func(a, b gen.ReportFinding) int {
		return cmp.Or(cmp.Compare(a.Severity, b.Severity), cmp.Compare(b.Seconds, a.Seconds),
			cmp.Compare(a.Rule, b.Rule), cmp.Compare(orEmpty(a.Member), orEmpty(b.Member)))
	})
}

func earliest(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func latest(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// memberOver is what this member's trends say about the days, for what does
// not add up.
func (s *Server) memberOver(from, to, now time.Time) (gen.ReportMember, error) {
	var out gen.ReportMember
	names := []string{"dns.queries", "process.cpu", "process.resident", "storage.database", "storage.free"}
	view, err := s.trends.View(now, trends.Year, names)
	if err != nil {
		return out, err
	}
	for i, series := range view.Series {
		var highest *trends.Sample
		var span *gen.ReportSpan
		for j := range series.Samples {
			d := &series.Samples[j]
			if d.At.Before(from) || !d.At.Before(to) || d.Max == nil || d.Avg == nil {
				continue
			}
			if highest == nil || *d.Max > *highest.Max {
				highest = d
			}
			if span == nil {
				span = &gen.ReportSpan{First: *d.Avg}
			}
			span.Last = *d.Avg
		}
		if highest == nil {
			continue
		}
		switch names[i] {
		case "dns.queries":
			out.Peak, out.PeakDay = highest.Max, &openapi_types.Date{Time: highest.At}
		case "process.cpu":
			out.Cpu = highest.Max
		case "process.resident":
			out.Memory = highest.Max
		case "storage.database":
			out.Database = span
		case "storage.free":
			out.Free = span
		}
	}
	return out, nil
}

// addReports adds the other members' reports to into.
func addReports(into *gen.Report, others []gen.Report) {
	for i := range others {
		o := &others[i]
		into.Members = append(into.Members, o.Members...)
		into.Findings = append(into.Findings, o.Findings...)
		addPeriod(&into.Period, &o.Period)
		if o.Before != nil {
			addPeriod(into.Before, o.Before)
		}
	}
	worstFirst(into.Findings)
	slices.SortFunc(into.Members, func(a, b gen.ReportMember) int {
		return cmp.Compare(orEmpty(a.Member), orEmpty(b.Member))
	})
}

func addPeriod(into, o *gen.ReportPeriod) {
	into.Queries += o.Queries
	into.Nxdomain += o.Nxdomain
	into.Refused += o.Refused
	into.Servfail += o.Servfail
	into.Dropped += o.Dropped
	into.Requests += o.Requests
	into.Failed += o.Failed
	into.SignInsRefused += o.SignInsRefused
	into.Writes += o.Writes
	into.Findings += o.Findings
	into.FindingSeconds += o.FindingSeconds
	into.Estimated = into.Estimated || o.Estimated
	into.DnsLatency = addLatency(into.DnsLatency, o.DnsLatency)
	into.ApiLatency = addLatency(into.ApiLatency, o.ApiLatency)
	into.WriteLatency = addLatency(into.WriteLatency, o.WriteLatency)

	for _, z := range o.Zones {
		same := func(have gen.ZoneQueryCount) bool { return orEmpty(have.Zone) == orEmpty(z.Zone) }
		if i := slices.IndexFunc(into.Zones, same); i >= 0 {
			into.Zones[i].Count += z.Count
		} else {
			into.Zones = append(into.Zones, z)
		}
	}
	into.Zones = mostAsked(into.Zones)

	for _, d := range o.Days {
		for i := range into.Days {
			if have := &into.Days[i]; have.Day.Equal(d.Day.Time) {
				have.Queries += d.Queries
				have.Recorded = max(have.Recorded, d.Recorded)
			}
		}
	}
}

func addLatency(a, b *gen.ReportLatency) *gen.ReportLatency {
	return written(bucketsOf(a).Plus(bucketsOf(b)))
}

// changesOver counts the commits of the days, which every member has all of.
func (s *Server) changesOver(ctx context.Context, from, to time.Time) (gen.ReportChanges, error) {
	out := gen.ReportChanges{}
	var made, before []store.CommitCount
	err := s.store.View(ctx, func(r store.Reader) (err error) {
		if made, err = r.CountCommits(ctx, from, to); err != nil {
			return err
		}
		before, err = r.CountCommits(ctx, from.Add(-to.Sub(from)), from)
		return err
	})
	if err != nil {
		return out, err
	}
	actors, zones := map[string]int{}, map[string]int{}
	for _, c := range made {
		if c.Source == journal.SourceSystem {
			out.Automatic += c.N
			continue
		}
		out.Made += c.N
		actors[c.Actor] += c.N
		zones[c.Zone.String()] += c.N
	}
	for _, c := range before {
		if c.Source != journal.SourceSystem {
			out.Before += c.N
		}
	}
	out.Actors, out.Zones = mostOf(actors), mostOf(zones)
	return out, nil
}

// mostOf is the largest counts, the largest first.
func mostOf(counts map[string]int) []gen.ReportCount {
	out := make([]gen.ReportCount, 0, len(counts))
	for value, n := range counts {
		out = append(out, gen.ReportCount{Value: value, Count: n})
	}
	slices.SortFunc(out, func(a, b gen.ReportCount) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Value, b.Value))
	})
	return out[:min(len(out), reportChanges)]
}
