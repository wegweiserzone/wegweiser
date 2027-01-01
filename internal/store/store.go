package store

import (
	"context"
	"iter"
	"net/netip"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/journal"
	"github.com/wegweiserzone/wegweiser/internal/zone"
)

// Backend names a persistence implementation.
type Backend string

const (
	// BackendSQLite is the embedded default, one file, no server.
	BackendSQLite Backend = "sqlite"
	// BackendPostgres is the optional backend for large deployments.
	BackendPostgres Backend = "postgres"
)

// Capabilities reports what a backend can do beyond the common interface, so a
// caller can adapt without asserting on the concrete type.
type Capabilities struct {
	Backend Backend

	// ConcurrentWriters is false for SQLite, which serializes writers itself.
	ConcurrentWriters bool

	// ListenNotify is true when the backend can push change notifications
	// instead of being polled. False for SQLite.
	ListenNotify bool
}

// Reader is the read-only surface of the store, satisfied by both [Store] and
// [Tx] so a helper written against it works inside or outside a transaction.
//
// A lookup that finds nothing returns [ErrNotFound], never a nil result. The
// streaming methods yield each item with a nil error; on failure they yield a
// nil item with the error and stop, so the error must be tested on every step.
type Reader interface {
	// ZoneByID returns one zone.
	ZoneByID(ctx context.Context, id zone.ZoneID) (*zone.Zone, error)

	// ZoneByName returns the zone whose apex is exactly name. It does not walk
	// up looking for an enclosing zone: which zone answers a query is decided
	// against the snapshot, never the database (invariant 2).
	ZoneByName(ctx context.Context, name zone.Name) (*zone.Zone, error)

	// ListZones returns one page of zones in canonical name order.
	ListZones(ctx context.Context, f ZoneFilter) (Page[*zone.Zone], error)

	// IterZones streams every zone, disabled ones included, in canonical name
	// order. It exists for the snapshot rebuild, which wants each zone once and
	// has no reason to carry a cursor.
	IterZones(ctx context.Context) iter.Seq2[*zone.Zone, error]

	// ReverseZoneFor returns the most specific reverse zone covering addr,
	// which is where an address record's PTR belongs. Longest prefix wins, so a
	// classless RFC 2317 child beats the /24 delegating to it.
	ReverseZoneFor(ctx context.Context, addr netip.Addr) (*zone.Zone, error)

	// RecordByID returns one record.
	RecordByID(ctx context.Context, id zone.RecordID) (*zone.Record, error)

	// ListRecords returns one page of records in canonical order.
	ListRecords(ctx context.Context, f RecordFilter) (Page[*zone.Record], error)

	// IterRecords streams every record a filter selects, in canonical order and
	// whatever page the filter names. For whoever needs all of them it replaces
	// reading page after page, each of which may be sorted anew.
	IterRecords(ctx context.Context, f RecordFilter) iter.Seq2[*zone.Record, error]

	// IterZoneRecords streams every record of a zone, disabled ones included,
	// in canonical order. It must not materialize the zone: a large one holds
	// millions of records.
	IterZoneRecords(ctx context.Context, id zone.ZoneID) iter.Seq2[*zone.Record, error]

	// RecordsByAddress returns every A and AAAA record pointing at addr, across
	// all zones. Reverse automation asks before generating a second PTR.
	RecordsByAddress(ctx context.Context, addr netip.Addr) ([]*zone.Record, error)

	// ManagedBy returns the records generated from the given source record.
	ManagedBy(ctx context.Context, id zone.RecordID) ([]*zone.Record, error)

	// ManagedByZone streams the records generated from any record of a zone and
	// living somewhere else, in canonical order. Deleting a zone takes them
	// with it, written out rather than cascaded, because the removals belong to
	// the journal of the zone they are in.
	ManagedByZone(ctx context.Context, id zone.ZoneID) iter.Seq2[*zone.Record, error]

	// CommitByID returns one journal commit with its events. Not named Commit:
	// this interface is embedded in [Tx], where that would read as the method
	// ending the transaction.
	CommitByID(ctx context.Context, id journal.CommitID) (*journal.Commit, error)

	// ListCommits returns one page of commit metadata, newest first and without
	// events. The events of one commit are fetched by identifier.
	ListCommits(ctx context.Context, f CommitFilter) (Page[*journal.Commit], error)

	// CountCommits is how many commits were made from since on and before until,
	// by zone, actor and source, in no particular order.
	CountCommits(ctx context.Context, since, until time.Time) ([]CommitCount, error)

	// TokenByHash resolves an API token by the SHA-256 of its secret. Unknown,
	// revoked and expired tokens all return [ErrNotFound], so a caller cannot
	// tell which of the three it hit.
	TokenByHash(ctx context.Context, hash []byte) (*Token, error)

	// TSIGKeyByName resolves the key a transfer request names. A revoked key
	// is not found: its secret is gone and nothing can be verified with it.
	TSIGKeyByName(ctx context.Context, name zone.Name) (*TSIGKey, error)

	// TSIGKeyByID returns one key, revoked or not, which is how a client asks
	// to see a secret it has already been shown once.
	TSIGKeyByID(ctx context.Context, id TSIGKeyID) (*TSIGKey, error)

	// ListTSIGKeys returns every key, revoked ones included, so the interface
	// can show what a secondary used to sign with. A revoked key carries no
	// secret.
	ListTSIGKeys(ctx context.Context) ([]*TSIGKey, error)

	// ListTokens returns every token, including revoked and expired ones.
	// Secrets are not stored and cannot be returned.
	ListTokens(ctx context.Context) ([]*Token, error)

	// Setting returns one JSON-encoded setting value.
	Setting(ctx context.Context, key string) ([]byte, error)

	// AppliedIndex returns how far into the replicated log this node has got,
	// and zero when nothing replicated has reached it. Zero is not a position a
	// log entry can occupy, so it needs no error of its own.
	AppliedIndex(ctx context.Context) (uint64, error)

	// MemberID returns the identifier this node is a member of a cluster by,
	// and the empty string when it has never been given one. Like the applied
	// index it is node-local: no log snapshot carries it and no restore
	// replaces it (docs/decisions/d42-membership-lives-in-the-log.md).
	MemberID(ctx context.Context) (string, error)

	// NodeSetting returns one node-local value, and nil when nothing is stored.
	// Like the member identifier it is node-local: no log snapshot carries it
	// and no restore replaces it (docs/decisions/d55-the-api-speaks-tls.md).
	NodeSetting(ctx context.Context, key string) ([]byte, error)

	// Trends returns the rows of one round of this node's trends, in slot
	// order. Node-local like the settings above: no log snapshot carries them
	// and no restore replaces them
	// (docs/decisions/d59-a-server-keeps-its-own-trends.md).
	Trends(ctx context.Context, tier int) ([]TrendRow, error)

	// Findings returns this node's findings that are still open or ended at
	// since or later, newest first. Node-local like its trends
	// (docs/decisions/d60-a-server-says-when-something-is-wrong.md).
	Findings(ctx context.Context, since time.Time) ([]FindingRow, error)

	// ExportReplicated streams everything a cluster replicates, which is what a
	// log snapshot is made of
	// (docs/decisions/d30-what-a-log-snapshot-contains.md). Call it inside
	// [Store.View] to have the stream describe one state.
	//
	// The items arrive grouped by kind, settings first and then tokens, keys,
	// zones, records and commits, so that a restore meets a zone before the
	// records in it. Within the records that is as far as the ordering goes: a
	// generated record points at the record it was derived from, which may
	// arrive after it, so a backend that enforces the reference has to hold the
	// check until the whole stream is in.
	ExportReplicated(ctx context.Context) iter.Seq2[*Replicated, error]
}

// Writer is the mutating surface, reachable only through [Store.Update], so
// nothing writes outside a transaction. Methods taking a pointer write back the
// timestamps the store owns.
type Writer interface {
	// StampAs is the time the rest of this transaction stores as its own, in place
	// of the store's clock. Every member of a cluster carries out a change, each
	// at another moment, and what it stores has to be the same.
	StampAs(at time.Time)

	// CreateZone stores a new zone. It returns [ErrConflict] if the apex is
	// already taken.
	CreateZone(ctx context.Context, z *zone.Zone) error

	// UpdateZone replaces a zone's settings. It does not touch its records.
	UpdateZone(ctx context.Context, z *zone.Zone) error

	// DeleteZone removes a zone and its records. Its journal stays, which the
	// schema explains where journal_commits is defined: a commit outlives the
	// zone it describes, or deleting one would erase the record of who did it.
	DeleteZone(ctx context.Context, id zone.ZoneID) error

	// SetZoneSerial advances a zone serial. Separate from UpdateZone because
	// the serial belongs to the journal, not to whoever is editing the zone.
	SetZoneSerial(ctx context.Context, id zone.ZoneID, serial zone.Serial) error

	// InsertRecord stores a new record. It returns [ErrConflict] if an
	// identical resource record is already in the same RRset (RFC 2181 §5).
	InsertRecord(ctx context.Context, r *zone.Record) error

	// UpdateRecord replaces a record in place, keeping its identity so its
	// comment, history and generated PTR stay attached.
	UpdateRecord(ctx context.Context, r *zone.Record) error

	// DeleteRecord removes one record, and with it anything generated from it.
	DeleteRecord(ctx context.Context, id zone.RecordID) error

	// DeleteRRset removes every record of one owner name, class and type. The
	// RRset is the unit DNS operates on (RFC 2181 §5), and enumerating members
	// first would race with whoever adds one in between.
	DeleteRRset(ctx context.Context, id zone.ZoneID, key zone.RRsetKey) error

	// AppendCommit stores a commit and its events. It returns [ErrConflict] if
	// the zone already has a commit producing that serial, which is the last
	// line of defence for one commit per serial step.
	AppendCommit(ctx context.Context, c *journal.Commit) error

	// CreateToken stores a new API token.
	CreateToken(ctx context.Context, t *Token) error

	// CreateTSIGKey stores a new key.
	CreateTSIGKey(ctx context.Context, k *TSIGKey) error

	// RevokeTSIGKey marks a key unusable and clears its secret. The row stays
	// so the name and the dates can still be read; the material does not,
	// because nothing would read it again.
	RevokeTSIGKey(ctx context.Context, id TSIGKeyID, at time.Time) error

	// RevokeToken marks a token unusable. Tokens are not deleted, so the audit
	// log keeps naming the token behind each change.
	RevokeToken(ctx context.Context, id TokenID, at time.Time) error

	// TouchToken records that a token authenticated a request. It is advisory:
	// an implementation may batch or drop these writes, and no caller may
	// depend on the value it reads back.
	TouchToken(ctx context.Context, id TokenID, at time.Time) error

	// PutSetting stores a JSON-encoded setting value, replacing any previous
	// one.
	PutSetting(ctx context.Context, key string, value []byte) error

	// SetAppliedIndex records how far into the replicated log this node has
	// got. It belongs in the same transaction as the batch that log entry
	// carried, and means nothing written on its own.
	//
	// The index only moves forward, and whoever applies the log is what keeps
	// it that way: the store records what it is told.
	SetAppliedIndex(ctx context.Context, index uint64) error

	// ClearAppliedIndex forgets the position, for a node about to start a log
	// of its own. The old one counted the entries of another.
	ClearAppliedIndex(ctx context.Context) error

	// SetMemberID records the identifier this node is a member of a cluster
	// by. It is written once: setting the one already held again changes
	// nothing, and setting another returns [ErrConflict], because a member
	// whose identifier changed would graft one member's history onto another's.
	SetMemberID(ctx context.Context, id string) error

	// ClearMemberID forgets the identifier, for a node that was given one and
	// has been in no cluster since.
	ClearMemberID(ctx context.Context) error

	// PutNodeSetting stores a node-local value, replacing any previous one.
	// The bytes are the caller's to encode.
	PutNodeSetting(ctx context.Context, key string, value []byte) error

	// PutTrend stores one row of this node's trends, replacing whatever held
	// its slot in its round. The data is the caller's to encode.
	PutTrend(ctx context.Context, row TrendRow) error

	// PutFinding stores a finding of this node. One with no ID is new and is
	// given one; any other replaces the finding of that ID, which must exist.
	PutFinding(ctx context.Context, row *FindingRow) error

	// PruneFindings forgets the findings that ended before before, and every
	// ended one but the keep that started last. A finding still open is kept.
	PruneFindings(ctx context.Context, before time.Time, keep int) error
}

// TrendRow is one slot of one round of a node's trends: the interval that
// starts at At, and what was measured in it.
type TrendRow struct {
	Tier, Slot int
	At         time.Time
	Data       []byte
}

// FindingRow is one thing a node found wrong: under which rule and for which
// signal, from Started until Ended, nil while it lasts. Seen is the last time
// it still held. Value is what started it, Peak the worst it got, and Usual
// what the signal is otherwise, for a finding that compares with that.
type FindingRow struct {
	ID                              int64
	Rule, Signal, Severity, Summary string
	Started, Seen                   time.Time
	Ended                           *time.Time
	Value, Peak                     float64
	Usual                           *float64
}

// Tx is a read-write transaction. Reads inside it see its own uncommitted
// writes.
type Tx interface {
	Reader
	Writer
}

// Store is a persistence backend.
type Store interface {
	Reader

	// Update runs fn inside one write transaction, committing if fn returns nil
	// and rolling back otherwise. Writers are serialized: SQLite by
	// construction, Postgres by asking.
	//
	// The Tx must not outlive fn or be used from another goroutine.
	Update(ctx context.Context, fn func(tx Tx) error) error

	// View runs fn inside one read transaction, for a caller that needs several
	// reads to see the same state.
	View(ctx context.Context, fn func(r Reader) error) error

	// ReplaceReplicated throws away every replicated row this store holds and
	// rebuilds it from in, in one transaction, together with the log index the
	// content is current as of.
	//
	// It is the only operation here that destroys data it was not asked about,
	// and it is meant to: restoring a log snapshot replaces what a node holds
	// rather than merging into it. What survives is what is node-local, minus
	// the one node-local field that lives on a replicated row, a token's last
	// use, which is rebuilt as never used.
	//
	// The index is written in the same transaction as the content, for the
	// reason a batch's is (D24): the two disagreeing after a power cut is a
	// node that quietly holds a state it does not know the age of.
	ReplaceReplicated(ctx context.Context, index uint64, in iter.Seq2[*Replicated, error]) error

	// Migrate brings the schema up to what this build expects. It returns
	// [ErrSchemaTooNew] if the database was written by a newer build.
	Migrate(ctx context.Context) error

	// Ping checks that the backend is reachable. Nothing on the serving path
	// asks it: /healthz reports whether there is a snapshot to answer queries
	// from, which is a question about the data plane rather than the database.
	Ping(ctx context.Context) error

	// Capabilities reports optional backend features.
	Capabilities() Capabilities

	// Close releases the backend. Transactions still running are rolled back.
	Close() error
}
