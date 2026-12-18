package api

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/oapi-codegen/nullable"

	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/cluster"
	"github.com/wegweiserzone/wegweiser/internal/findings"
)

// GetFindings answers with what this member found wrong in its own trends,
// and in a cluster with what every other member found, unless another member
// is the one asking (D60).
func (s *Server) GetFindings(
	ctx context.Context, req gen.GetFindingsRequestObject,
) (gen.GetFindingsResponseObject, error) {
	if s.findings == nil {
		return nil, &apiError{
			status: http.StatusNotFound,
			kind:   typeNotFound,
			title:  "Not found",
			detail: "this server keeps no findings",
		}
	}
	now := s.now()
	since := now.Add(-24 * time.Hour)
	if req.Params.Since != nil {
		since = *req.Params.Since
		if since.Before(now.Add(-findings.KeepFor)) {
			return nil, badRequest("since reaches back %d days at most", int(findings.KeepFor.Hours()/24))
		}
	}

	own, err := s.findings.Since(ctx, since)
	if err != nil {
		return nil, internal(err)
	}
	member := nullable.NewNullNullable[string]()
	if s.cluster != nil {
		id, _ := s.cluster.Member()
		member = nullable.NewNullableWithValue(id)
	}
	out := gen.GetFindings200JSONResponse{Findings: make([]gen.ServerFinding, 0, len(own))}
	for i := range own {
		out.Findings = append(out.Findings, serverFinding(member, &own[i]))
	}
	if s.cluster != nil && ctx.Value(viaClusterPort{}) == nil {
		theirs, aerr := s.askForFindings(ctx, since, now)
		if aerr != nil {
			return nil, aerr
		}
		out.Findings = append(out.Findings, theirs...)
		slices.SortStableFunc(out.Findings, func(a, b gen.ServerFinding) int { return b.Started.Compare(a.Started) })
	}
	out.Verdict = verdictOf(out.Findings)
	return out, nil
}

// askForFindings asks every other member but a witness, which keeps no
// trends, for its findings, all at once. One that does not answer is a
// finding of its own, kept nowhere.
func (s *Server) askForFindings(ctx context.Context, since, now time.Time) ([]gen.ServerFinding, error) {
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
	path := "/findings?since=" + url.QueryEscape(since.Format(time.RFC3339Nano))

	answers := make([][]gen.ServerFinding, len(st.Members))
	var wg sync.WaitGroup
	for i, m := range st.Members {
		if m.ID == self || cluster.IsWitness(m.ID) {
			continue
		}
		wg.Go(func() {
			var got gen.ServerFindings
			if aerr := askMember(ctx, client, m.Address, identity, path, &got); aerr != nil {
				answers[i] = []gen.ServerFinding{{
					Member:   nullable.NewNullableWithValue(m.ID),
					Rule:     "member.unreachable",
					Severity: gen.ServerFindingSeverityWarn,
					Summary:  "Could not ask " + m.ID + ": " + aerr.Error(),
					Started:  now,
					Ended:    nullable.NewNullNullable[time.Time](),
					Usual:    nullable.NewNullNullable[float64](),
				}}
				return
			}
			answers[i] = got.Findings
		})
	}
	wg.Wait()
	return slices.Concat(answers...), nil
}

func serverFinding(member nullable.Nullable[string], f *findings.Finding) gen.ServerFinding {
	ended := nullable.NewNullNullable[time.Time]()
	if f.Ended != nil {
		ended = nullable.NewNullableWithValue(*f.Ended)
	}
	return gen.ServerFinding{
		Member: member, Rule: f.Rule, Signal: f.Signal, Severity: gen.ServerFindingSeverity(f.Severity),
		Summary: f.Summary, Started: f.Started, Ended: ended, Value: f.Value, Peak: f.Peak, Usual: valueOrNull(f.Usual),
	}
}

// verdictOf is the worst of the findings still open.
func verdictOf(all []gen.ServerFinding) gen.ServerFindingsVerdict {
	verdict := gen.ServerFindingsVerdictOk
	for i := range all {
		if !all[i].Ended.IsNull() {
			continue
		}
		if all[i].Severity == gen.ServerFindingSeverityCrit {
			return gen.ServerFindingsVerdictCrit
		}
		verdict = gen.ServerFindingsVerdictWarn
	}
	return verdict
}
