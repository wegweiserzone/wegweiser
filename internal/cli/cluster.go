package cli

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/cli/output"
	"github.com/wegweiserzone/wegweiser/internal/trends"
)

// newClusterCommand groups what a node does about the servers it keeps its
// data in step with.
func newClusterCommand(opts *options) *cobra.Command {
	f := clientFlags{opts: opts}

	cmd := &cobra.Command{
		Use:   "cluster",
		Short: "Start a cluster, and manage its members",
		Long: "A cluster is a few servers holding the same zones, kept in step through one\n" +
			"log, so that every one of them answers what any change made.\n\n" +
			"A node takes part once its configuration file has a cluster section. One\n" +
			"node starts the cluster with `weg cluster init`, and every other one joins\n" +
			"it from its first start, with `weg serve --join`. A member leaves with\n" +
			"`weg cluster leave`, or is taken out from another with `weg cluster remove`.\n\n" +
			"More at https://wegweiser.zone/docs/cluster/",
		Args: usageArgs(cobra.NoArgs),
		Example: "  weg cluster status\n" +
			"  weg cluster status --watch\n" +
			"  weg cluster init\n" +
			"  weg cluster remove ns3",
		RunE: func(c *cobra.Command, _ []string) error { return c.Help() },
	}
	f.register(cmd)

	cmd.AddCommand(newClusterStatusCommand(opts, &f))
	cmd.AddCommand(newClusterInitCommand(opts, &f))
	cmd.AddCommand(newClusterLeaveCommand(opts, &f))
	cmd.AddCommand(newClusterRemoveCommand(opts, &f))
	return cmd
}

// clusterStarted is what starting a cluster reports.
type clusterStarted struct {
	Member  string `json:"member"`
	Address string `json:"address"`
}

func newClusterInitCommand(opts *options, f *clientFlags) *cobra.Command {
	return &cobra.Command{
		Use:   "init",
		Short: "Start a cluster with this server as its first member",
		Long: "Make the server the only member of a new cluster, with everything it holds:\n" +
			"zones, tokens, keys and settings. It is done once, on one server, and\n" +
			"needs the admin scope.\n\n" +
			"The server needs a cluster section in its configuration file, and is\n" +
			"refused if it is a member of a cluster already.",
		Args:    usageArgs(cobra.NoArgs),
		Example: "  weg cluster init\n  weg cluster init --server 10.0.0.5:8053",

		RunE: func(c *cobra.Command, _ []string) error {
			return runClusterInit(c.Context(), opts, f)
		},
	}
}

func runClusterInit(ctx context.Context, opts *options, f *clientFlags) error {
	client, err := f.client()
	if err != nil {
		return err
	}
	resp, err := client.InitClusterWithResponse(ctx)
	if err != nil {
		return err
	}
	if resp.JSON200 == nil {
		return apiError(resp.HTTPResponse.StatusCode, resp.Body)
	}

	got := clusterStarted{Member: resp.JSON200.Id, Address: resp.JSON200.Address}
	return opts.Printer().Print(got, func(w io.Writer) error {
		_, werr := fmt.Fprintf(w,
			"started a cluster; this server is its first member, %s at %s\n"+
				"another server joins it from its first start: weg serve --join %s\n",
			got.Member, got.Address, got.Address)
		return werr
	})
}

func newClusterStatusCommand(opts *options, f *clientFlags) *cobra.Command {
	var watch bool

	cmd := &cobra.Command{
		Use:     "status",
		Aliases: []string{"show", "members"},
		Short:   "Say whether the cluster takes writes, and how far each member has got",
		Long: "Say first whether the cluster takes writes and how many more voters it can\n" +
			"lose before it stops, then list the members as the server's copy of the\n" +
			"cluster's configuration has them, with the role each holds, which one\n" +
			"leads, and how far each has got through the log. The server asks every\n" +
			"other member as it answers, and one that does not answer within a couple\n" +
			"of seconds is listed as not reached, with why.\n\n" +
			"A member that has left the cluster over an entry it could not apply says\n" +
			"where it stopped and why.\n\n" +
			"More at https://wegweiser.zone/docs/cluster/",
		Args: usageArgs(cobra.NoArgs),
		Example: "  weg cluster status\n" +
			"  weg cluster status --watch\n" +
			"  weg cluster status --server 10.0.0.6:8053 --output json",

		RunE: func(c *cobra.Command, _ []string) error {
			if watch {
				return watchClusterStatus(c.Context(), opts, f)
			}
			st, err := clusterStatus(c.Context(), f)
			if err != nil {
				return err
			}
			return showClusterStatus(opts, st)
		},
	}
	cmd.Flags().BoolVarP(&watch, "watch", "w", false, "ask again every two seconds until interrupted")
	return cmd
}

func showClusterStatus(opts *options, st *gen.ClusterStatus) error {
	p := opts.Printer()
	return p.Print(st, func(w io.Writer) error { return printClusterStatus(w, p, st) })
}

// clusterStatus asks the server for the cluster as it sees it.
func clusterStatus(ctx context.Context, f *clientFlags) (*gen.ClusterStatus, error) {
	client, err := f.client()
	if err != nil {
		return nil, err
	}
	resp, err := client.GetClusterWithResponse(ctx)
	if err != nil {
		return nil, err
	}
	if resp.JSON200 == nil {
		return nil, apiError(resp.HTTPResponse.StatusCode, resp.Body)
	}
	return resp.JSON200, nil
}

// watchInterval is how often --watch asks again: often enough to see a member
// go, and no more often than a member waits for another one to answer.
const watchInterval = 2 * time.Second

// watchClusterStatus asks again and again until interrupted. A failure is
// part of what is being watched, a server switched off among them, so it is
// shown in place of the status rather than ending the watch.
func watchClusterStatus(ctx context.Context, opts *options, f *clientFlags) error {
	// On a terminal each answer replaces the last; into a pipe they follow
	// one another.
	redraw := output.IsTerminal(opts.stdout) && opts.Printer().Format() == output.FormatText
	for {
		if redraw {
			fmt.Fprint(opts.stdout, "\033[H\033[2J")
		}
		st, err := clusterStatus(ctx, f)
		if err == nil {
			if opts.Printer().Format() == output.FormatYAML {
				fmt.Fprintln(opts.stdout, "---") // each answer is a document of its own
			}
			err = showClusterStatus(opts, st)
		}
		// An interrupt in the middle of asking is caught below, with the rest.
		if err != nil && ctx.Err() == nil {
			fmt.Fprintf(opts.stderr, "weg: %s\n", output.Clean(err.Error()))
		}
		select {
		case <-ctx.Done():
			// Interrupting is how a watch ends, not how it fails.
			return nil
		case <-time.After(watchInterval):
		}
	}
}

// verdict says whether the cluster takes writes, as the member asked sees it,
// and how close it is to not taking them: the line somebody asking "is the
// cluster all right" reads and stops at.
func verdict(p *output.Printer, st *gen.ClusterStatus) string {
	q := st.Quorum
	if q == nil {
		return ""
	}
	led := false
	for _, m := range st.Members {
		led = led || m.Leader
	}
	count := fmt.Sprintf("%d of %d voters answered, %d needed", q.Answered, q.Voters, q.Needed)
	switch spare := q.Answered - q.Needed; {
	case spare < 0:
		return p.Paint(output.ColorRed, "takes no writes") + ": " + count
	case !led:
		return p.Paint(output.ColorYellow, "takes no writes until a leader is elected") + ": " + count
	case spare == 0:
		return p.Paint(output.ColorYellow, "takes writes, and the next voter lost stops them") + ": " + count
	case spare == 1:
		return p.Paint(output.ColorGreen, "takes writes, and can lose one voter") + ": " + count
	default:
		return p.Paint(output.ColorGreen, fmt.Sprintf("takes writes, and can lose %d voters", spare)) +
			": " + count
	}
}

func printClusterStatus(w io.Writer, p *output.Printer, st *gen.ClusterStatus) error {
	switch {
	case st.Removed:
		_, err := fmt.Fprintf(w, "%s %s at %s has been taken out of the cluster.\n%s",
			p.Paint(output.ColorRed, "left:"), st.Self.Id, st.Self.Address, afterLeaving)
		return err
	case st.Behind != nil:
		where := fmt.Sprintf("entry %d", st.Behind.Entry)
		if st.Behind.Entry == 0 {
			where = "a log snapshot"
		}
		_, err := fmt.Fprintf(w, "%s %s at %s has left the cluster: it stopped at %s, %s, because %s.\n"+
			"It answers queries with what it held then and refuses writes. Repair it by removing it\n"+
			"from the cluster, discarding its database and its Raft directory, and joining it again.\n",
			p.Paint(output.ColorRed, "behind:"), st.Self.Id, st.Self.Address, where,
			since(&st.Behind.Since), st.Behind.Reason)
		return err
	case !st.Replicating:
		_, err := fmt.Fprintf(w, "%s at %s is in no cluster yet. `weg cluster init` starts one with it,\n"+
			"or it joins one when started with `weg serve --join`.\n", st.Self.Id, st.Self.Address)
		return err
	}

	// The log grows with every write, so a member that is current says the one
	// entry it is at, and only one that is behind says both.
	state := "current at entry " + grouped(st.Applied)
	if st.Applied < st.Committed {
		state = p.Paint(output.ColorYellow, grouped(st.Committed-st.Applied)+" entries behind") +
			fmt.Sprintf(": applied %s of %s", grouped(st.Applied), grouped(st.Committed))
	}
	if v := verdict(p, st); v != "" {
		if _, err := fmt.Fprintf(w, "%s  %s\n", p.Paint(output.ColorDim, "cluster"), v); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(w, "%s    %s at %s, %s\n\n", p.Paint(output.ColorDim, "asked"),
		st.Self.Id, st.Self.Address, state); err != nil {
		return err
	}

	furthest := st.Committed
	for _, m := range st.Members {
		if m.Progress != nil {
			furthest = max(furthest, m.Progress.Committed)
		}
	}

	// LOG is last: it is the one column painted, and an escape sequence in any
	// other would push the columns after it out of line.
	t := newTable(w, "MEMBER", "ADDRESS", "ROLE", "VERSION", "CONTACT", "LOG")
	var trouble []string
	for _, m := range st.Members {
		var marks []string
		if m.Id == st.Self.Id {
			marks = append(marks, "this one")
		}
		if m.Leader {
			marks = append(marks, "leader")
		}
		name := m.Id
		if len(marks) > 0 {
			name += " (" + strings.Join(marks, ", ") + ")"
		}
		if m.Trouble != nil {
			trouble = append(trouble, fmt.Sprintf("%s: %s\n", m.Id, *m.Trouble))
		}
		t.row(name, m.Address, string(m.Role), versionOf(m, st.Version), contactOf(m.Progress),
			progress(p, m.Progress, furthest))
	}
	if err := t.flush(); err != nil {
		return err
	}
	if len(trouble) > 0 {
		_, err := fmt.Fprintf(w, "\n%s", strings.Join(trouble, ""))
		return err
	}
	return nil
}

// progress says how far a member has got, measured against the furthest
// commit any member reported (docs/decisions/d47-status-asks-every-member.md).
func progress(p *output.Printer, g *gen.ClusterProgress, furthest int64) string {
	switch {
	case g == nil:
		return p.Paint(output.ColorYellow, "not reached")
	case g.Behind != nil:
		return p.Paint(output.ColorRed, fmt.Sprintf("stopped at %d", g.Behind.Entry))
	case g.Removed:
		return p.Paint(output.ColorRed, "left")
	case g.Applied < furthest:
		return p.Paint(output.ColorYellow, grouped(furthest-g.Applied)+" entries behind")
	}
	return "current"
}

// grouped is a log entry as a person reads a long number: 1,234,567.
func grouped(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// versionOf is the version a member said it runs, marked where it differs
// from the member asked. A witness counts its versions on its own, and is
// never compared (docs/decisions/d61-every-member-says-how-closely-it-follows.md).
func versionOf(m gen.ClusterMemberState, own *string) string {
	if m.Progress == nil || m.Progress.Version == nil {
		return "-"
	}
	v := *m.Progress.Version
	if own != nil && v != *own && m.Role != gen.ClusterMemberStateRoleWitness {
		return v + " (differs)"
	}
	return v
}

// contactOf is how long ago a member last heard from its leader, and a dash
// where it has nobody to hear from or did not say.
func contactOf(g *gen.ClusterProgress) string {
	if g == nil || g.LeaderContactMs == nil {
		return "-"
	}
	return trends.Millis(float64(*g.LeaderContactMs))
}

// afterLeaving is what becomes of a member taken out of its cluster, and the
// two ways on from there (docs/decisions/d46-a-member-that-has-left.md).
const afterLeaving = "It answers queries with what it held and refuses writes. To join it again,\n" +
	"discard its database and its Raft directory and start it with --join; to run\n" +
	"it on its own, discard its Raft directory only.\n"

// clusterMemberRemoved is what leaving, or removing a member, reports.
type clusterMemberRemoved struct {
	Member string `json:"member"`
}

func newClusterLeaveCommand(opts *options, f *clientFlags) *cobra.Command {
	var yes bool

	cmd := &cobra.Command{
		Use:   "leave",
		Short: "Take this server out of its cluster",
		Long: "Take the server out of the cluster it is a member of. Any member can be\n" +
			"asked; the one leading carries it out. Needs the admin scope.\n\n" +
			"The server goes on answering queries with what it held, and refuses\n" +
			"writes. Joining it again takes an emptied database. A member that is off,\n" +
			"or has stopped over a change it could not apply, cannot ask for itself:\n" +
			"take it out from another with `weg cluster remove`.\n\n" +
			"More at https://wegweiser.zone/docs/cluster/",
		Args:    usageArgs(cobra.NoArgs),
		Example: "  weg cluster leave --server 10.0.0.6:8053\n  weg cluster leave --yes",

		RunE: func(c *cobra.Command, _ []string) error {
			return runClusterLeave(c.Context(), opts, f, yes)
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "leave without asking")
	return cmd
}

func runClusterLeave(ctx context.Context, opts *options, f *clientFlags, yes bool) error {
	client, err := f.client()
	if err != nil {
		return err
	}
	st, err := clusterStatus(ctx, f)
	if err != nil {
		return err
	}
	self := st.Self
	if !st.Replicating {
		return fmt.Errorf("%s at %s is in no cluster, so there is nothing to leave", self.Id, self.Address)
	}

	if !yes {
		warnAboutMajority(opts, st, self.Id)
		if cerr := confirm(opts, fmt.Sprintf(
			"take %s at %s out of its cluster", self.Id, self.Address)); cerr != nil {
			return cerr
		}
	}
	if rerr := removeMember(ctx, client, self.Id); rerr != nil {
		return rerr
	}

	got := clusterMemberRemoved{Member: self.Id}
	return opts.Printer().Print(got, func(w io.Writer) error {
		_, werr := fmt.Fprintf(w, "%s has left the cluster. %s", self.Id, afterLeaving)
		return werr
	})
}

func newClusterRemoveCommand(opts *options, f *clientFlags) *cobra.Command {
	var yes bool

	cmd := &cobra.Command{
		Use:     "remove ID",
		Aliases: []string{"rm"},
		Short:   "Take another member out of the cluster",
		Long: "Take a member out of the cluster, naming it the way `weg cluster status`\n" +
			"does. This is for the member that cannot ask for itself: one that is off,\n" +
			"or has stopped over a change it could not apply. Needs the admin scope.\n\n" +
			"The cluster's only voter cannot be removed. Take out a member that is off\n" +
			"before one that is running: removing a running voter while another is off\n" +
			"can leave the rest without a majority.\n\n" +
			"More at https://wegweiser.zone/docs/cluster/",
		Args:    usageArgs(cobra.ExactArgs(1)),
		Example: "  weg cluster remove ns3\n  weg cluster remove ns3 --yes",

		RunE: func(c *cobra.Command, args []string) error {
			return runClusterRemove(c.Context(), opts, f, args[0], yes)
		},
		ValidArgsFunction: completeClusterMembers(f),
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "remove without asking")
	return cmd
}

func runClusterRemove(ctx context.Context, opts *options, f *clientFlags, id string, yes bool) error {
	client, err := f.client()
	if err != nil {
		return err
	}
	// Asked first, for the member's role and what its going does to the
	// majority. Without an answer the removal can still be tried: the server
	// is what decides.
	st, serr := clusterStatus(ctx, f)
	if !yes {
		if serr == nil {
			warnAboutMajority(opts, st, id)
		}
		if cerr := confirm(opts, fmt.Sprintf("take the member %s out of the cluster", id)); cerr != nil {
			return cerr
		}
	}
	if rerr := removeMember(ctx, client, id); rerr != nil {
		return rerr
	}

	// D48: a witness is known by its identifier, and answers no queries, so
	// there is nothing it goes on answering.
	after := "if it is running, it answers queries with what it held and refuses writes"
	if strings.HasPrefix(id, "witness-") {
		after = "the witness no longer votes, and has nothing it answers"
	}
	got := clusterMemberRemoved{Member: id}
	return opts.Printer().Print(got, func(w io.Writer) error {
		_, werr := fmt.Fprintf(w, "took %s out of the cluster; %s\n", id, after)
		return werr
	})
}

// warnAboutMajority says, before a member is taken out, what that leaves of
// the majority a write needs. Taking out a voter that answers while another
// is off is how a cluster stops taking writes, and it is easier to say so
// before than to explain after (docs/decisions/d46-a-member-that-has-left.md).
func warnAboutMajority(opts *options, st *gen.ClusterStatus, id string) {
	q := st.Quorum
	if q == nil || q.Answered < q.Needed {
		// Without a majority now, the removal is refused anyway.
		return
	}
	var target *gen.ClusterMemberState
	for i := range st.Members {
		if st.Members[i].Id == id {
			target = &st.Members[i]
		}
	}
	if target == nil {
		return
	}
	p := opts.Printer()
	if target.Role == gen.ClusterMemberStateRoleNonvoter {
		fmt.Fprintf(opts.stderr, "%s does not vote, so writes go on as they are.\n", id)
		return
	}

	voters, answered := q.Voters-1, q.Answered
	if target.Progress != nil && !target.Progress.Removed && target.Progress.Behind == nil {
		answered--
	}
	needed := voters/2 + 1
	afterwards := fmt.Sprintf("Afterwards %d voters remain, %d of them answered here, and %d are needed",
		voters, answered, needed)
	switch {
	case answered < needed:
		fmt.Fprintf(opts.stderr, "%s: %s.\n", afterwards,
			p.Paint(output.ColorRed, "the cluster would take no writes"))
	case answered == needed:
		fmt.Fprintf(opts.stderr, "%s: %s.\n", afterwards,
			p.Paint(output.ColorYellow, "writes go on, and the next voter lost stops them"))
	default:
		fmt.Fprintf(opts.stderr, "%s: writes go on.\n", afterwards)
	}
}

func removeMember(ctx context.Context, client *gen.ClientWithResponses, id string) error {
	resp, err := client.RemoveClusterMemberWithResponse(ctx, id)
	if err != nil {
		return err
	}
	if resp.HTTPResponse.StatusCode != http.StatusNoContent {
		return apiError(resp.HTTPResponse.StatusCode, resp.Body)
	}
	return nil
}
