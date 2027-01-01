package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/apply"
	"github.com/wegweiserzone/wegweiser/internal/cluster"
	"github.com/wegweiserzone/wegweiser/internal/config"
	"github.com/wegweiserzone/wegweiser/internal/metrics"
	"github.com/wegweiserzone/wegweiser/internal/store"
	"github.com/wegweiserzone/wegweiser/internal/suggest"
)

// joinFlags say which member to ask, and in what role, when this node is to
// join a cluster (docs/decisions/d44-starting-and-joining.md). They are not
// settings: they name an act done once, which is why the file has no place
// for them. A service is given them through its environment (D58).
type joinFlags struct {
	addr string
	role string
}

// The variables that stand in for --join and --role, which a systemd drop-in
// or a container sets without repeating the command line (D58).
const (
	joinEnv = "WEG_JOIN"
	roleEnv = "WEG_ROLE"
)

// fromEnv takes from the environment what the command line did not say. A
// flag that was given wins, as it does for every setting (D11).
func (j *joinFlags) fromEnv(changed func(flag string) bool) {
	if v := os.Getenv(joinEnv); v != "" && !changed("join") {
		j.addr = v
	}
	if v := os.Getenv(roleEnv); v != "" && !changed("role") {
		j.role = v
	}
}

// check refuses a combination that cannot mean anything.
func (j joinFlags) check(cfg *config.Config) error {
	switch {
	case j.addr == "" && j.role != string(cluster.RoleVoter):
		return errors.New("--role (" + roleEnv + ") says what to join as, and needs --join (" + joinEnv + ")")
	case j.addr == "":
		return nil
	case cfg.Cluster == nil:
		return errors.New("--join (" + joinEnv + ") needs a cluster section in the configuration file: " +
			"the address to advertise and the cluster's secret")
	case j.role != string(cluster.RoleVoter) && j.role != string(cluster.RoleNonvoter):
		return fmt.Errorf("the role %q is not a role; a node joins as %s or %s, and a witness is "+
			"a program of its own, wegwitness%s", j.role, cluster.RoleVoter, cluster.RoleNonvoter,
			suggest.DidYouMean(j.role, []string{string(cluster.RoleVoter), string(cluster.RoleNonvoter)}))
	}
	return nil
}

// refuseLoneMember stops a cluster member that is started without its cluster
// section. It would take writes that no other member ever sees, and keep them
// once it is back in the cluster (docs/decisions/d46-a-member-that-has-left.md).
func refuseLoneMember(cfg *config.Config) error {
	if cfg.Cluster != nil {
		return nil
	}
	dir := config.RaftDir(cfg.Database.Value)
	member, err := cluster.HasHistory(dir)
	if err != nil || !member {
		return err
	}
	return fmt.Errorf("the database %s is a cluster member's, whose log is in %s, and this server is started "+
		"without a cluster section; name the configuration file that has it with --config, or discard that "+
		"directory to run alone with what the database holds", cfg.Database.Value, dir)
}

// clusterPort is this node's cluster port, opened before the applier is built
// because the applier's writes go through the member that serves on it.
type clusterPort struct {
	id   string
	tr   *cluster.Transport
	mux  *cluster.Mux
	repl *cluster.Replication
}

// openClusterPort listens on the cluster port. Nothing is a member yet: that
// waits for the applier and the query path, which the member applies the log
// through.
func openClusterPort(ctx context.Context, cfg *config.Cluster, st store.Store, log *slog.Logger) (*clusterPort, error) {
	id, err := cluster.Identity(ctx, st, cfg.Dir, cfg.ID.Value)
	if err != nil {
		return nil, err
	}
	tr, err := cluster.New(cluster.Config{
		Secret:    cfg.Secret,
		OnRefused: refusedTo(log),
	})
	if err != nil {
		return nil, err
	}
	l, err := new(net.ListenConfig).Listen(ctx, "tcp", cfg.Listen.Value)
	if err != nil {
		return nil, fmt.Errorf("listen on %s for the cluster: %w", cfg.Listen.Value, err)
	}
	return &clusterPort{id: id, tr: tr, mux: tr.Serve(l), repl: &cluster.Replication{}}, nil
}

// refusedTo logs the connections the cluster port turned away. A port a network
// can reach is probed by strangers, so a refusal is worth seeing and is not a
// fault of this server. Once a minute, or they could fill the log with it.
func refusedTo(log *slog.Logger) func(net.Addr, error) {
	failing, refusing := onceAMinute(), onceAMinute()
	return func(remote net.Addr, err error) {
		if remote == nil { // nobody was let in far enough to have an address
			if failing() {
				log.Error("the cluster port takes no connections", "reason", err.Error())
			}
			return
		}
		if refusing() {
			log.Warn("turned a connection to the cluster port away, which is said once a minute at most",
				"remote", remote.String(), "reason", err.Error())
		}
	}
}

// onceAMinute returns what says yes to one call a minute.
func onceAMinute() func() bool {
	var last atomic.Int64
	return func() bool {
		now, was := time.Now().UnixNano(), last.Load()
		if since := now - was; since >= 0 && since < int64(time.Minute) {
			return false
		}
		return last.CompareAndSwap(was, now)
	}
}

// startMember brings this node's member up, and has it ask to join when the
// command line says to.
func startMember(
	ctx context.Context, cfg *config.Cluster, port *clusterPort, join joinFlags,
	st store.Store, applier *apply.Applier, loader cluster.Loader, met *metrics.Metrics,
	log *slog.Logger, report func(error),
) (*cluster.Node, error) {
	node, err := cluster.Start(cluster.NodeConfig{
		ID: port.id, Advertise: cfg.Advertise.Value, Dir: cfg.Dir,
		Transport: port.tr, Mux: port.mux,
		Store: st, Applier: applier, Loader: loader,
		Logger: log, OnError: report, OnLogWrite: met.ObserveLogWrite,
	})
	if err != nil {
		return nil, err
	}
	port.repl.Bind(node)
	met.SetStallSource(func() bool { return node.Left() != nil })
	met.SetFollowingSource(func() (metrics.Following, bool) {
		f, ok := node.Following()
		return metrics.Following(f), ok
	})

	switch {
	case join.addr == "":
	case node.Replicating():
		// A unit file that keeps the flag is harmless, and restarting a
		// repaired member with the same line is exactly its rejoin (D44).
		log.Info("this node is a cluster member already; --join is ignored", "member", port.id)
		if join.role == string(cluster.RoleVoter) {
			node.FinishJoin(join.addr)
		}
	default:
		if herr := refuseHeldContent(ctx, st); herr != nil {
			return nil, errors.Join(herr, node.Close())
		}
		log.Info("asking to join the cluster", "member", port.id, "via", join.addr, "role", join.role)
		if jerr := node.Join(ctx, join.addr, cluster.Role(join.role)); jerr != nil {
			return nil, errors.Join(jerr, node.Close())
		}
	}
	return node, nil
}

// refuseHeldContent stops a node that would join with data of its own. What
// it holds is in no entry of the cluster's log, so it would either be thrown
// away by the first log snapshot or, worse, outlive it on this node alone
// (docs/decisions/d32-what-else-the-cluster-replicates.md).
func refuseHeldContent(ctx context.Context, st store.Store) error {
	held := map[store.ReplicatedKind]int{}
	err := st.View(ctx, func(r store.Reader) error {
		for item, ierr := range r.ExportReplicated(ctx) {
			if ierr != nil {
				return ierr
			}
			held[item.Kind]++
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("look at what this node holds before it joins: %w", err)
	}
	if len(held) == 0 {
		return nil
	}
	found := make([]string, 0, len(held))
	for kind, n := range held {
		found = append(found, fmt.Sprintf("%d %s", n, kind))
	}
	sort.Strings(found)
	return fmt.Errorf("a node joins a cluster with an empty database, and this one holds %s; "+
		"start it on a new one, or start a cluster from this one with `weg cluster init`",
		strings.Join(found, ", "))
}

// printMemberStatus adds a line about the cluster to what serve reports at
// start, when this node has a cluster section.
func printMemberStatus(w io.Writer, m *memberStatus) error {
	if m == nil {
		return nil
	}
	state := "not in a cluster yet"
	if m.Replicating {
		state = "a cluster member"
	}
	_, err := fmt.Fprintf(w, "this node is %s, as %s on %s; Raft keeps its log in %s\n",
		state, m.Member, m.Advertise, m.RaftDir)
	return err
}
