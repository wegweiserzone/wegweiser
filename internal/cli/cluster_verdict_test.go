package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/cli/output"
)

// voters builds a status of voters, the first leading where led is set, the
// ones named in off not reached.
func voters(led bool, quorum *gen.ClusterQuorum, ids []string, off ...string) *gen.ClusterStatus {
	st := &gen.ClusterStatus{Replicating: true, Quorum: quorum, Self: gen.ClusterMember{Id: ids[0]}}
	for i, id := range ids {
		m := gen.ClusterMemberState{Id: id, Role: gen.ClusterMemberStateRoleVoter, Leader: led && i == 0}
		if !strings.Contains(strings.Join(off, " "), id) {
			m.Progress = &gen.ClusterProgress{}
		}
		st.Members = append(st.Members, m)
	}
	return st
}

func TestVerdict(t *testing.T) {
	t.Parallel()
	p := output.New(new(bytes.Buffer), new(bytes.Buffer), output.FormatText)
	three := []string{"ns1", "ns2", "ns3"}

	tests := []struct {
		name string
		st   *gen.ClusterStatus
		want string
	}{
		{"all there", voters(true, &gen.ClusterQuorum{Voters: 3, Needed: 2, Answered: 3}, three),
			"takes writes, and can lose one voter: 3 of 3 voters answered, 2 needed"},
		{"one off", voters(true, &gen.ClusterQuorum{Voters: 3, Needed: 2, Answered: 2}, three, "ns3"),
			"takes writes, and the next voter lost stops them: 2 of 3 voters answered, 2 needed"},
		{"two off", voters(false, &gen.ClusterQuorum{Voters: 3, Needed: 2, Answered: 1}, three, "ns2", "ns3"),
			"takes no writes: 1 of 3 voters answered, 2 needed"},
		{"between leaders", voters(false, &gen.ClusterQuorum{Voters: 3, Needed: 2, Answered: 3}, three),
			"takes no writes until a leader is elected: 3 of 3 voters answered, 2 needed"},
		{"five, all there", voters(true, &gen.ClusterQuorum{Voters: 5, Needed: 3, Answered: 5},
			[]string{"a", "b", "c", "d", "e"}),
			"takes writes, and can lose 2 voters: 5 of 5 voters answered, 3 needed"},
		{"not counted", voters(true, nil, three), ""},
	}
	for _, tt := range tests {
		if got := verdict(p, tt.st); got != tt.want {
			t.Errorf("%s: verdict = %q, want %q", tt.name, got, tt.want)
		}
	}
}

// Before a member is taken out, what that leaves of the majority is said, and
// the case that stops writes is the one it is there for.
func TestWarnAboutMajority(t *testing.T) {
	t.Parallel()
	three := []string{"ns1", "ns2", "ns3"}
	oneOff := voters(true, &gen.ClusterQuorum{Voters: 3, Needed: 2, Answered: 2}, three, "ns3")

	tests := []struct {
		name string
		st   *gen.ClusterStatus
		id   string
		want string
	}{
		{"the one that is off", oneOff, "ns3",
			"Afterwards 2 voters remain, 2 of them answered here, and 2 are needed: writes go on, and the next voter lost stops them."},
		{"a running one while another is off", oneOff, "ns2",
			"Afterwards 2 voters remain, 1 of them answered here, and 2 are needed: the cluster would take no writes."},
		{"no majority to start with", voters(false, &gen.ClusterQuorum{Voters: 3, Needed: 2, Answered: 1},
			three, "ns2", "ns3"), "ns2", ""},
	}
	for _, tt := range tests {
		var errOut bytes.Buffer
		opts := &options{stdout: new(bytes.Buffer), stderr: &errOut, format: output.FormatText}
		warnAboutMajority(opts, tt.st, tt.id)
		if got := strings.TrimSpace(errOut.String()); got != tt.want {
			t.Errorf("%s: said %q, want %q", tt.name, got, tt.want)
		}
	}
}

// A log grows with every write, so the line about the member asked gives one
// number while it is current, grouped, and both only while it is behind.
func TestClusterStatusReadsALongLog(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		applied, committed int64
		want               string
	}{
		{1234567, 1234567, "asked    ns1 at 192.0.2.1:8054, current at entry 1,234,567"},
		{1234560, 1234567, "asked    ns1 at 192.0.2.1:8054, 7 entries behind: applied 1,234,560 of 1,234,567"},
		{59, 59, "asked    ns1 at 192.0.2.1:8054, current at entry 59"},
	} {
		st := &gen.ClusterStatus{
			Replicating: true, Applied: c.applied, Committed: c.committed,
			Self: gen.ClusterMember{Id: "ns1", Address: "192.0.2.1:8054"},
		}
		var out bytes.Buffer
		p := output.New(&out, new(bytes.Buffer), output.FormatText)
		if err := printClusterStatus(&out, p, st); err != nil {
			t.Fatalf("print: %v", err)
		}
		var asked string
		for line := range strings.Lines(out.String()) {
			if strings.HasPrefix(line, "asked") {
				asked = strings.TrimRight(line, "\n")
			}
		}
		if asked != c.want {
			t.Errorf("applied %d of %d reads %q, want %q", c.applied, c.committed, asked, c.want)
		}
	}
}

// D61: the table says each member's version, marking one that differs from
// the member asked but never the witness, and how long ago each member heard
// from the leader.
func TestClusterStatusShowsVersionsAndContact(t *testing.T) {
	t.Parallel()
	str := func(s string) *string { return &s }
	ms := func(n int64) *int64 { return &n }
	st := &gen.ClusterStatus{
		Replicating: true, Applied: 9, Committed: 9, Version: str("0.13.0"),
		Self: gen.ClusterMember{Id: "ns2", Address: "192.0.2.2:8054"},
		Members: []gen.ClusterMemberState{
			{Id: "ns1", Address: "192.0.2.1:8054", Role: gen.ClusterMemberStateRoleVoter, Leader: true,
				Progress: &gen.ClusterProgress{Applied: 9, Committed: 9, Version: str("0.13.0")}},
			{Id: "ns2", Address: "192.0.2.2:8054", Role: gen.ClusterMemberStateRoleVoter,
				Progress: &gen.ClusterProgress{Applied: 9, Committed: 9, Version: str("0.13.0"), LeaderContactMs: ms(42)}},
			{Id: "ns3", Address: "192.0.2.3:8054", Role: gen.ClusterMemberStateRoleNonvoter,
				Progress: &gen.ClusterProgress{Applied: 7, Committed: 9, Version: str("0.12.0"), LeaderContactMs: ms(1250)}},
			{Id: "w1", Address: "192.0.2.9:8054", Role: gen.ClusterMemberStateRoleWitness,
				Progress: &gen.ClusterProgress{Applied: 9, Committed: 9, Version: str("0.3.0")}},
			{Id: "ns4", Address: "192.0.2.4:8054", Role: gen.ClusterMemberStateRoleVoter, Trouble: str("not reached: connection refused")},
		},
	}
	var out bytes.Buffer
	p := output.New(&out, new(bytes.Buffer), output.FormatText)
	if err := printClusterStatus(&out, p, st); err != nil {
		t.Fatalf("print: %v", err)
	}
	rows := map[string][]string{}
	for line := range strings.Lines(out.String()) {
		if f := strings.Fields(line); len(f) > 0 {
			rows[f[0]] = f
		}
	}
	for id, want := range map[string]string{
		"MEMBER": "MEMBER ADDRESS ROLE VERSION CONTACT LOG",
		"ns1":    "ns1 (leader) 192.0.2.1:8054 voter 0.13.0 - current",
		"ns2":    "ns2 (this one) 192.0.2.2:8054 voter 0.13.0 42 ms current",
		"ns3":    "ns3 192.0.2.3:8054 nonvoter 0.12.0 (differs) 1.25 s 2 entries behind",
		"w1":     "w1 192.0.2.9:8054 witness 0.3.0 - current",
		"ns4":    "ns4 192.0.2.4:8054 voter - - not reached",
	} {
		if got := strings.Join(rows[id], " "); got != want {
			t.Errorf("row %s = %q, want %q", id, got, want)
		}
	}
}
