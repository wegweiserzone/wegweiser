package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hashicorp/raft"
	raftboltdb "github.com/hashicorp/raft-boltdb/v2"

	"github.com/wegweiserzone/wegweiser/internal/apply"
	"github.com/wegweiserzone/wegweiser/internal/store"
)

// A node's settings. Raft's own timeouts are its defaults for a local network,
// and like these they are fixed rather than configured, for the reason D29
// gives its retry count: an operator has nothing to choose them by, and a
// cluster spread over a wide area wants zone transfer instead
// (docs/decisions/d25-cluster-shape.md).
const (
	snapshotsKept     = 2
	raftLog           = "raft.db"
	streamPool        = 3
	streamTimeout     = 10 * time.Second
	membershipTimeout = 10 * time.Second
	proposeTimeout    = 10 * time.Second
)

// ErrNotLeader is a proposal made to a member that is not leading. It is the
// cue to forward the write (docs/decisions/d40-a-write-reaches-the-leader.md).
var ErrNotLeader = errors.New("cluster: this member is not the leader")

// ErrUnconfirmed is a change that was in the log when this member lost the
// lead, or gave it up because it could not carry the change out. The next leader
// commits it or drops it, and this one cannot tell.
var ErrUnconfirmed = errors.New("cluster: this member lost the lead before the change was confirmed")

// ErrMember is a cluster started on a node that is in one already. A cluster
// is started once, by one node (docs/decisions/d44-starting-and-joining.md).
var ErrMember = errors.New("cluster: this node is a cluster member already")

// ErrRemoved is a member that has been taken out of the cluster, by leaving or
// by being removed (docs/decisions/d46-a-member-that-has-left.md).
var ErrRemoved = errors.New("cluster: this member has been taken out of the cluster")

// errRemoved is what a write arriving at such a member is refused with.
var errRemoved = fmt.Errorf("%w; it answers queries with what it held and refuses writes, "+
	"so send them to a member. Join it again by discarding its store and its Raft directory "+
	"and starting it with --join, or run it alone by discarding its Raft directory only "+
	"(docs/decisions/d46-a-member-that-has-left.md)", ErrRemoved)

// ErrNoMember is a member named for removal that the cluster does not have.
var ErrNoMember = errors.New("cluster: the cluster has no member by that identifier")

// ErrLastVoter is the removal of the only voter. Raft refuses it too: a
// cluster without a voter can neither lead nor commit anything again.
var ErrLastVoter = errors.New("cluster: that member is the cluster's only voter, and a cluster needs one")

// NodeConfig is what a [Node] needs.
type NodeConfig struct {
	// ID identifies this member for as long as it is one
	// (docs/decisions/d42-membership-lives-in-the-log.md).
	ID string

	// Advertise is where the other members reach this one, as host:port.
	Advertise string

	// Dir is where Raft keeps its log and its snapshots. The store is kept
	// elsewhere; D24 says why Raft's log is not in it.
	Dir string

	Transport *Transport
	Mux       *Mux

	Store   store.Store
	Applier *apply.Applier
	Loader  Loader

	// Logger is where Raft's lines go. Nil discards them.
	Logger *slog.Logger

	// OnError hears about an entry this member could not carry out, and about
	// it leaving the cluster over one. May be nil.
	OnError func(error)

	// OnLogWrite hears how long each write to Raft's log took to reach the
	// disk (docs/decisions/d64-a-write-says-where-its-time-went.md). May be nil.
	OnLogWrite func(time.Duration)

	// retry is how patiently an entry is tried before the member gives up on
	// it. The zero value is the fixed policy D29 calls for; tests shorten it.
	retry retryPolicy

	// trailingLogs is how many entries a snapshot leaves behind it. Zero is
	// Raft's default; a test lowers it to make a late member start from a
	// snapshot rather than from the log.
	trailingLogs uint64
}

// Node is this server's member of a cluster.
type Node struct {
	raft    *raft.Raft
	logs    *raftboltdb.BoltStore
	trans   *raft.NetworkTransport
	tr      *Transport
	machine *fsm
	joins   net.Listener
	id      raft.ServerID
	addr    raft.ServerAddress
	report  func(error)
	log     *slog.Logger
	// started is when this member came up, the silence a member counts until it
	// first hears from a leader.
	started time.Time
	// settled is the last term [Node.Settle] has waited in.
	settled atomic.Uint64
	// admitting is held while a node is being added.
	admitting sync.Mutex

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// Start brings the member up. A member that has never been part of a cluster
// holds no Raft state, and waits to be added by one that is, or to be told to
// start one with [Node.Bootstrap].
func Start(cfg NodeConfig) (_ *Node, err error) {
	switch {
	case cfg.ID == "":
		return nil, errors.New("cluster: a member needs an identifier (docs/decisions/d42-membership-lives-in-the-log.md)")
	case cfg.Advertise == "":
		return nil, errors.New("cluster: a member needs an address the others can reach it at")
	case cfg.Dir == "":
		return nil, errors.New("cluster: a member needs a directory for Raft's log")
	case cfg.Transport == nil, cfg.Mux == nil:
		return nil, errors.New("cluster: a member needs a transport and the port it serves")
	case cfg.Store == nil, cfg.Applier == nil, cfg.Loader == nil:
		return nil, errors.New("cluster: a member needs a store, an applier and a loader")
	}

	if _, _, aerr := net.SplitHostPort(cfg.Advertise); aerr != nil {
		return nil, fmt.Errorf("cluster: the address to advertise: %w", aerr)
	}
	if merr := os.MkdirAll(cfg.Dir, 0o700); merr != nil {
		return nil, fmt.Errorf("cluster: the directory for Raft's log: %w", merr)
	}

	logger := cfg.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	report := cfg.OnError
	if report == nil {
		report = func(error) {}
	}
	rlog := newRaftLogger(logger)

	logs, err := raftboltdb.NewBoltStore(filepath.Join(cfg.Dir, raftLog))
	if err != nil {
		return nil, fmt.Errorf("cluster: open Raft's log: %w", err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, logs.Close())
		}
	}()
	snaps, err := raft.NewFileSnapshotStoreWithLogger(cfg.Dir, snapshotsKept, rlog)
	if err != nil {
		return nil, fmt.Errorf("cluster: open the log snapshots: %w", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		if err != nil {
			cancel()
		}
	}()
	// Buffered, so that a member which stalls before anybody is watching still
	// leaves once somebody is.
	leaving := make(chan struct{}, 1)
	machine := &fsm{
		ctx: ctx, applier: cfg.Applier, store: cfg.Store, loader: cfg.Loader,
		report: report, retry: cfg.retry,
		stalled: func(Stall) {
			select {
			case leaving <- struct{}{}:
			default:
			}
		},
	}
	if cerr := catchUp(ctx, machine, cfg.Store, snaps); cerr != nil {
		return nil, cerr
	}

	trans := raft.NewNetworkTransportWithConfig(&raft.NetworkTransportConfig{
		Stream:  &raftStream{l: cfg.Mux.Listener(StreamRaft), t: cfg.Transport, addr: advertised(cfg.Advertise)},
		MaxPool: streamPool,
		Timeout: streamTimeout,
		Logger:  rlog,
	})
	defer func() {
		if err != nil {
			err = errors.Join(err, trans.Close())
		}
	}()

	conf := raft.DefaultConfig()
	conf.LocalID = raft.ServerID(cfg.ID)
	conf.Logger = rlog
	// The store is on disk and knows how far it has got, so Raft replays from
	// its last snapshot onward over it instead of restoring the snapshot first,
	// which would empty the store only to fill it with what it held.
	conf.NoSnapshotRestoreOnStart = true
	if cfg.trailingLogs > 0 {
		conf.TrailingLogs = cfg.trailingLogs
	}

	var entries raft.LogStore = logs
	if cfg.OnLogWrite != nil {
		entries = timedLog{BoltStore: logs, wrote: cfg.OnLogWrite}
	}
	r, err := raft.NewRaft(conf, machine, entries, logs, snaps, trans)
	if err != nil {
		return nil, fmt.Errorf("cluster: start Raft: %w", err)
	}
	n := &Node{
		raft: r, logs: logs, trans: trans, machine: machine, joins: cfg.Mux.Listener(StreamJoin),
		id: conf.LocalID, addr: raft.ServerAddress(cfg.Advertise), report: report, tr: cfg.Transport,
		log: logger, ctx: ctx, cancel: cancel, started: time.Now(),
	}
	n.wg.Add(2)
	go n.watch(leaving)
	go n.serveJoins(n.joins)
	return n, nil
}

// watch waits for the state machine to give up on an entry, and then leaves.
func (n *Node) watch(leaving <-chan struct{}) {
	defer n.wg.Done()
	select {
	case <-leaving:
		n.leave()
	case <-n.ctx.Done():
	}
}

// leave is what a member does once it cannot go on applying the log
// (docs/decisions/d29-a-node-that-cannot-apply.md). It stops taking part in
// Raft and turns Raft streams away at its port, so that the others see it gone
// rather than slow. The query path is not touched, and nothing brings the
// member back by itself.
func (n *Node) leave() {
	if err := errors.Join(n.raft.Shutdown().Error(), n.trans.Close()); err != nil {
		n.report(fmt.Errorf("cluster: leave the cluster: %w", err))
	}
}

// Stalled reports whether this member has stopped applying the log, and where.
func (n *Node) Stalled() (Stall, bool) { return n.machine.stalledAt() }

// Left says why this member no longer takes part in the cluster, and is nil
// while it does. It stopped over an entry it could not apply
// (docs/decisions/d29-a-node-that-cannot-apply.md), or it was taken out
// (docs/decisions/d46-a-member-that-has-left.md). Either way it answers
// queries with what it held and refuses writes with this error.
func (n *Node) Left() error {
	if s, ok := n.Stalled(); ok {
		return s.Err()
	}
	if n.removed() {
		return errRemoved
	}
	return nil
}

// removed reports whether this member holds Raft state and its own copy of
// the configuration no longer lists it. A follower is sent the change that
// removes it; a leader that removes itself stops Raft, and still has the
// change in its copy.
func (n *Node) removed() bool {
	if n.raft.LastIndex() == 0 {
		return false
	}
	for _, srv := range n.raft.GetConfiguration().Configuration().Servers {
		if srv.ID == n.id {
			return false
		}
	}
	return true
}

// electionWait bounds how long [Node.Init] waits for a member alone in its
// new cluster to elect itself.
const electionWait = 30 * time.Second

// Replicating reports whether this member holds Raft state: it has started a
// cluster or been added to one. Until then it is an ordinary server (D44).
//
// A member that has stalled counts as replicating, so that a write made there
// is refused as one made on a member that is behind, rather than landing in
// its store unseen by any other.
func (n *Node) Replicating() bool {
	if _, ok := n.Stalled(); ok {
		return true
	}
	return n.raft.LastIndex() > 0
}

// Settle returns once this member may plan a write: it leads, and everything
// committed before now is applied here. A follower fails with [ErrNotLeader]
// before anything is planned
// (docs/decisions/d24-what-the-cluster-replicates.md).
//
// It waits for the log once a term. From then on all there is to apply is what
// this member proposed itself, and [Node.Propose] waited for that
// (docs/decisions/d65-a-leader-waits-for-the-log-once.md).
func (n *Node) Settle(ctx context.Context) error {
	if err := n.Left(); err != nil {
		return err
	}
	// Read before the wait, so that a term which begins during it counts as one
	// nobody has waited in.
	term := n.raft.CurrentTerm()
	if term == n.settled.Load() && n.IsLeader() {
		return nil
	}
	timeout := proposeTimeout
	if deadline, ok := ctx.Deadline(); ok {
		timeout = time.Until(deadline)
	}
	if err := n.raft.Barrier(timeout).Error(); err != nil {
		// Lost during the wait or before it: nothing has been planned yet.
		if errors.Is(err, raft.ErrNotLeader) || errors.Is(err, raft.ErrLeadershipLost) {
			return ErrNotLeader
		}
		return fmt.Errorf("cluster: wait for the log to be applied here: %w", err)
	}
	n.settled.Store(term)
	return nil
}

// Init makes this member the first of a new cluster, with everything its store
// holds (docs/decisions/d44-starting-and-joining.md).
//
// What the store held until now is in no entry of the log, so a member that
// joins later could not replay it. Init therefore ends with a log snapshot and
// nothing of the log left in front of it, and every member that joins starts
// from that snapshot. Run it through [apply.Applier.Exclusive], so that no
// write lands between the log beginning and the snapshot being taken.
func (n *Node) Init(ctx context.Context) error {
	if n.Replicating() {
		return ErrMember
	}
	if err := checkAddress(string(n.addr)); err != nil {
		return err
	}
	// A store that was in a cluster before still holds its position in that
	// log, and every entry of the new one up to there would be taken for
	// carried out.
	if err := n.machine.store.Update(ctx, func(tx store.Tx) error {
		return tx.ClearAppliedIndex(ctx)
	}); err != nil {
		return fmt.Errorf("cluster: forget the position in an earlier log: %w", err)
	}
	if err := n.Bootstrap(); err != nil {
		return fmt.Errorf("cluster: start a cluster: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, electionWait)
	defer cancel()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for !n.IsLeader() {
		select {
		case <-ctx.Done():
			return fmt.Errorf("cluster: this member has not come to lead its new cluster: %w", ctx.Err())
		case <-tick.C:
		}
	}
	return n.snapshotEverything()
}

// snapshotEverything writes a log snapshot and leaves nothing of the log
// before it, so that the next member to join has to start from the snapshot.
func (n *Node) snapshotEverything() error {
	if err := n.raft.Barrier(proposeTimeout).Error(); err != nil {
		return fmt.Errorf("cluster: wait for the log to be applied here: %w", err)
	}
	was := n.raft.ReloadableConfig()
	none := was
	none.TrailingLogs = 0
	if err := n.raft.ReloadConfig(none); err != nil {
		return fmt.Errorf("cluster: keep no log behind the first snapshot: %w", err)
	}
	serr := n.raft.Snapshot().Error()
	if serr != nil {
		serr = fmt.Errorf("cluster: write the first log snapshot: %w", serr)
	}
	return errors.Join(serr, n.raft.ReloadConfig(was))
}

// catchUp restores the newest log snapshot when the store is behind it.
//
// Raft does not restore on start here (see [Start]), and what that would get
// wrong is a store older than the snapshot: an earlier database put back under
// a newer log. The entries between the two may already be compacted away, and
// this is what fills the gap.
func catchUp(ctx context.Context, f *fsm, st store.Store, snaps raft.SnapshotStore) error {
	metas, err := snaps.List()
	if err != nil {
		return fmt.Errorf("cluster: list the log snapshots: %w", err)
	}
	if len(metas) == 0 {
		return nil
	}
	applied, err := st.AppliedIndex(ctx)
	if err != nil {
		return err
	}
	if applied >= metas[0].Index {
		return nil
	}
	_, rc, err := snaps.Open(metas[0].ID)
	if err != nil {
		return fmt.Errorf("cluster: open log snapshot %s: %w", metas[0].ID, err)
	}
	return f.Restore(rc)
}

// Bootstrap starts a cluster with this member as its only voter. It is done
// once, by one member, and refused by one that already holds Raft state
// (docs/decisions/d42-membership-lives-in-the-log.md).
func (n *Node) Bootstrap() error {
	return n.raft.BootstrapCluster(raft.Configuration{Servers: []raft.Server{
		{Suffrage: raft.Voter, ID: n.id, Address: n.addr},
	}}).Error()
}

// AddVoter makes the member at addr a voter.
func (n *Node) AddVoter(id, addr string) error {
	return n.membership(func() raft.IndexFuture {
		return n.raft.AddVoter(raft.ServerID(id), raft.ServerAddress(addr), 0, membershipTimeout)
	})
}

// AddNonvoter makes the member at addr one that receives the log and does not
// vote (docs/decisions/d25-cluster-shape.md).
func (n *Node) AddNonvoter(id, addr string) error {
	return n.membership(func() raft.IndexFuture {
		return n.raft.AddNonvoter(raft.ServerID(id), raft.ServerAddress(addr), 0, membershipTimeout)
	})
}

// Remove takes a member out of the cluster. Leaving is an act rather than an
// absence, and this is the act. A leader may remove itself, and stops taking
// part once the change is committed
// (docs/decisions/d46-a-member-that-has-left.md).
func (n *Node) Remove(id string) error {
	if err := n.Left(); err != nil {
		return err
	}
	found, voter, voters := false, false, 0
	for _, srv := range n.raft.GetConfiguration().Configuration().Servers {
		if srv.Suffrage == raft.Voter {
			voters++
		}
		if string(srv.ID) == id {
			found, voter = true, srv.Suffrage == raft.Voter
		}
	}
	switch {
	case !found:
		return ErrNoMember
	case voter && voters == 1:
		return ErrLastVoter
	}
	if err := n.keepsWitnessesFew(id, false); err != nil {
		return err
	}
	return n.membership(func() raft.IndexFuture {
		return n.raft.RemoveServer(raft.ServerID(id), 0, membershipTimeout)
	})
}

// membership makes a change to who is in the cluster, unless this member has
// left. It is asked before the change is made: Raft takes a configuration up
// as soon as it is in the log, so a leader removing itself would otherwise
// read as having left before its own removal had been answered.
func (n *Node) membership(change func() raft.IndexFuture) error {
	if err := n.Left(); err != nil {
		return err
	}
	if err := change().Error(); err != nil {
		return fmt.Errorf("cluster: change the membership: %w", whileLeading(err))
	}
	return nil
}

// Propose puts a batch into the log and waits until this member has applied
// it. Only the leader takes one; anywhere else it fails with [ErrNotLeader].
// So does a batch planned before this member lost the lead, though it leads
// again: another member may have written in between, and the batch would then
// fail on every member at once
// (docs/decisions/d65-a-leader-waits-for-the-log-once.md).
//
// A member that has stalled refuses it with an error saying that this member
// is behind, rather than that the cluster is. Where it stalls on this very batch
// the others carry it out, and the error is [ErrUnconfirmed].
func (n *Node) Propose(ctx context.Context, b *apply.Batch) error {
	if err := n.Left(); err != nil {
		return err
	}
	if b.Empty() {
		return nil
	}
	data, err := json.Marshal(b)
	if err != nil {
		return fmt.Errorf("cluster: encode the batch: %w", err)
	}
	timeout := proposeTimeout
	if deadline, ok := ctx.Deadline(); ok {
		timeout = time.Until(deadline)
	}

	if n.raft.CurrentTerm() != n.settled.Load() {
		return ErrNotLeader
	}
	f := n.raft.Apply(data, timeout)
	if err := f.Error(); err != nil {
		if s, ok := n.Stalled(); ok && !errors.Is(err, raft.ErrLeadershipLost) {
			return s.Err()
		}
		return fmt.Errorf("cluster: propose the batch: %w", whileLeading(err))
	}
	switch r := f.Response().(type) {
	case error:
		return fmt.Errorf("%w: %w", ErrUnconfirmed, r)
	case carriedOut:
		apply.CarriedOut(ctx, time.Duration(r))
	}
	return nil
}

// whileLeading tells a change that never reached the log from one that was in
// it when this member lost the lead.
func whileLeading(err error) error {
	switch {
	case errors.Is(err, raft.ErrNotLeader):
		return ErrNotLeader
	case errors.Is(err, raft.ErrLeadershipLost):
		return ErrUnconfirmed
	}
	return err
}

// Member is the identifier this node is a member by, and the address the
// others reach it at.
func (n *Node) Member() (id, addr string) { return string(n.id), string(n.addr) }

// MemberState is one member, as this node's copy of the configuration lists
// it.
type MemberState struct {
	ID      string
	Address string
	Role    Role
	Leader  bool
}

// Status is what this member knows: who the members are, as far as its copy
// of the configuration says, and how far it has got through the log itself.
// How far the others have got is theirs to say, and each one is asked
// (docs/decisions/d42-membership-lives-in-the-log.md).
type Status struct {
	// Members is empty on a member that has stopped taking part, whose copy
	// of the configuration Raft no longer hands out.
	Members []MemberState
	// Applied is the last entry this member has carried out, and Committed
	// the last one it knows to be committed. A member that keeps up has the
	// two equal, or nearly.
	Applied   uint64
	Committed uint64
	// Stall is where this member stopped, if it has left the cluster over an
	// entry it could not apply (docs/decisions/d29-a-node-that-cannot-apply.md).
	Stall *Stall
	// Removed says this member has been taken out of the cluster. Members is
	// then who it last knew to be in it
	// (docs/decisions/d46-a-member-that-has-left.md).
	Removed bool
}

// Status reports what this member knows of the cluster and of itself.
//
// How far it has got is Raft's count, which includes the entries Raft writes
// for itself and never hands over: one each time a leader is elected, and a
// barrier before that leader's first write. The store's own count skips those,
// so a member at rest would read as a few entries behind for ever. A member
// that has stopped is the exception: Raft went on counting entries it refused,
// and the store says where it really is.
func (n *Node) Status(ctx context.Context) (Status, error) {
	// Raft learns the commit index from a leader, so a member back from a
	// snapshot with none to hear from knows of nothing committed; what it
	// carried out was committed all the same.
	applied := n.raft.AppliedIndex()
	st := Status{Applied: applied, Committed: max(n.raft.CommitIndex(), applied), Removed: n.removed()}
	if s, ok := n.Stalled(); ok {
		held, err := n.machine.store.AppliedIndex(ctx)
		if err != nil {
			return Status{}, err
		}
		st.Applied, st.Stall = held, &s
		return st, nil
	}

	f := n.raft.GetConfiguration()
	if err := f.Error(); err != nil {
		return Status{}, fmt.Errorf("cluster: read the configuration: %w", err)
	}
	leader, _ := n.Leader()
	for _, srv := range f.Configuration().Servers {
		role := RoleNonvoter
		switch {
		case srv.Suffrage != raft.Voter:
		case IsWitness(string(srv.ID)):
			role = RoleWitness
		default:
			role = RoleVoter
		}
		st.Members = append(st.Members, MemberState{
			ID: string(srv.ID), Address: string(srv.Address), Role: role, Leader: string(srv.ID) == leader,
		})
	}
	return st, nil
}

// Following is how closely a member follows its leader
// (docs/decisions/d61-every-member-says-how-closely-it-follows.md).
type Following struct {
	// Contact is how long ago this member last heard from the leader, or since
	// it started where it has heard from none yet. Heard is false on the
	// leader, which has nobody to hear from.
	Contact time.Duration
	Heard   bool
	// Unapplied is how many entries are committed that this member has not
	// carried out yet.
	Unapplied uint64
}

// Following says how closely this member follows its leader. It is false on
// a node in no cluster, and on a member that has stopped or left, whose
// silence is expected rather than a fault.
func (n *Node) Following() (Following, bool) {
	// Raft's own state is not enough: a follower about to settle on another leader
	// may write that over the one it was stopped with.
	if n.ctx.Err() != nil || !n.Replicating() || n.raft.State() == raft.Shutdown || n.Left() != nil {
		return Following{}, false
	}
	var f Following
	if applied, committed := n.raft.AppliedIndex(), n.raft.CommitIndex(); committed > applied {
		f.Unapplied = committed - applied
	}
	if !n.IsLeader() {
		last := n.raft.LastContact()
		if last.IsZero() {
			last = n.started
		}
		f.Contact, f.Heard = time.Since(last), true
	}
	return f, true
}

// DialForward opens a stream to the member at addr that carries a write
// forwarded to it (docs/decisions/d40-a-write-reaches-the-leader.md).
func (n *Node) DialForward(ctx context.Context, addr string) (net.Conn, error) {
	return n.tr.Dial(ctx, addr, StreamForward)
}

// IsLeader reports whether this member is leading.
func (n *Node) IsLeader() bool { return n.raft.State() == raft.Leader }

// Leader names the member leading, as far as this one knows. Both are empty
// while there is none.
func (n *Node) Leader() (id, addr string) {
	a, i := n.raft.LeaderWithID()
	return string(i), string(a)
}

// Close stops taking part in the cluster. The query path is not touched: a
// member that stops is one that stops voting, not one that stops answering.
func (n *Node) Close() error {
	n.handOver()
	// First after that, so that an entry being retried gives up now rather
	// than after a minute, and so that the watch stops waiting for a stall.
	n.cancel()
	err := errors.Join(n.raft.Shutdown().Error(), n.joins.Close())
	n.wg.Wait()
	return errors.Join(err, n.trans.Close(), n.logs.Close())
}

// handOver gives leadership to another voter before a leader stops. Without
// it the others go on waiting for heartbeats until they notice it is gone,
// and every write is refused until one of them has been elected.
//
// A witness is passed over, because it would only hand leadership on again
// (docs/decisions/d48-a-witness-is-known-by-its-identifier.md). Raft picks
// the voter furthest along when no witness could be picked instead.
//
// A hand-over that fails is logged rather than reported: it fails when the
// others are gone already, which is how a whole cluster is shut down, and the
// member stops either way. Raft gives up on it after an election timeout.
func (n *Node) handOver() {
	if !n.IsLeader() {
		return
	}
	f := n.raft.GetConfiguration()
	if f.Error() != nil {
		return
	}
	var candidates []raft.Server
	witnesses := false
	for _, srv := range f.Configuration().Servers {
		switch {
		case srv.Suffrage != raft.Voter || srv.ID == n.id:
		case IsWitness(string(srv.ID)):
			witnesses = true
		default:
			candidates = append(candidates, srv)
		}
	}
	if len(candidates) == 0 {
		return
	}
	if !witnesses {
		if err := n.raft.LeadershipTransfer().Error(); err != nil {
			n.log.Warn("stopping without handing leadership on", "reason", err.Error())
		}
		return
	}
	// Each in turn, because the first named may be the one that is down, and
	// Raft gives up on a voter only after an election timeout.
	for _, to := range candidates {
		err := n.raft.LeadershipTransferToServer(to.ID, to.Address).Error()
		if err == nil || !n.IsLeader() {
			return
		}
		n.log.Warn("leadership not taken", "member", string(to.ID), "reason", err.Error())
	}
	n.log.Warn("stopping without handing leadership on", "reason", "no voter took it")
}

// timedLog is Raft's log with a clock around what the disk has to take before
// an entry counts.
type timedLog struct {
	*raftboltdb.BoltStore
	wrote func(time.Duration)
}

func (l timedLog) StoreLogs(entries []*raft.Log) error {
	since := time.Now()
	err := l.BoltStore.StoreLogs(entries)
	l.wrote(time.Since(since))
	return err
}

// advertised is an address as the configuration gives it. The others look a
// host name up themselves: what this machine takes its own name for is often
// 127.0.1.1, and that is every other machine as well.
type advertised string

func (advertised) Network() string  { return "tcp" }
func (a advertised) String() string { return string(a) }

// raftStream is the cluster port's Raft streams, as the stream layer Raft's
// network transport runs on.
type raftStream struct {
	l    net.Listener
	t    *Transport
	addr net.Addr
}

var _ raft.StreamLayer = (*raftStream)(nil)

func (s *raftStream) Accept() (net.Conn, error) { return s.l.Accept() }
func (s *raftStream) Close() error              { return s.l.Close() }

// Addr is the address this member advertises. Raft hands it to the others, so
// it is the one they can reach rather than the one the port is bound to.
func (s *raftStream) Addr() net.Addr { return s.addr }

func (s *raftStream) Dial(address raft.ServerAddress, timeout time.Duration) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return s.t.Dial(ctx, string(address), StreamRaft)
}
