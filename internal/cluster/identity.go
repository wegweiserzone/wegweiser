package cluster

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/hashicorp/raft"
	raftboltdb "github.com/hashicorp/raft-boltdb/v2"
	"go.etcd.io/bbolt"
	bolterrors "go.etcd.io/bbolt/errors"

	"github.com/wegweiserzone/wegweiser/internal/id"
	"github.com/wegweiserzone/wegweiser/internal/store"
)

// Identity returns the identifier this node is a member by, minting one the
// first time it is asked (docs/decisions/d42-membership-lives-in-the-log.md).
//
// configured is what the configuration file names, and may be empty. It is
// taken as it stands until the node has been in a cluster; from then on the
// file is held to it. A member whose identifier changed would graft one
// member's history onto another's, so a file that disagrees with what the
// store holds is refused rather than obeyed. dir is Raft's directory, which
// says whether there is any history.
func Identity(ctx context.Context, st store.Store, dir, configured string) (string, error) {
	if IsWitness(configured) {
		return "", fmt.Errorf("cluster: %q begins %q, which is how a witness is named, and this node "+
			"holds data; name it otherwise (docs/decisions/d48-a-witness-is-known-by-its-identifier.md)",
			configured, WitnessPrefix)
	}
	member := false
	if configured != "" {
		var err error
		if member, err = hasHistory(dir, 0); err != nil {
			return "", err
		}
	}
	var is string
	err := st.Update(ctx, func(tx store.Tx) error {
		held, err := tx.MemberID(ctx)
		if err != nil {
			return err
		}
		switch {
		case held != "" && (configured == "" || held == configured):
			is = held
			return nil
		case held != "" && member:
			return fmt.Errorf("cluster: this node is member %q and its configuration names it %q; "+
				"a member's identifier never changes (docs/decisions/d42-membership-lives-in-the-log.md)",
				held, configured)
		case held != "":
			// Named by a start that never got into a cluster.
			if cerr := tx.ClearMemberID(ctx); cerr != nil {
				return cerr
			}
			is = configured
		case configured != "":
			is = configured
		default:
			is = id.New()
		}
		return tx.SetMemberID(ctx, is)
	})
	if err != nil {
		return "", err
	}
	return is, nil
}

// HasHistory reports whether dir is the Raft directory of a cluster member. One
// that another process has open is: only a member that runs holds it.
func HasHistory(dir string) (bool, error) {
	has, err := hasHistory(dir, time.Second)
	if errors.Is(err, bolterrors.ErrTimeout) {
		return true, nil
	}
	return has, err
}

// hasHistory reports whether Raft's directory holds the log of a cluster this
// node started or was added to. It waits for a process that has the log open,
// forever where patience is zero.
func hasHistory(dir string, patience time.Duration) (_ bool, err error) {
	path := filepath.Join(dir, raftLog)
	if _, serr := os.Stat(path); errors.Is(serr, fs.ErrNotExist) {
		return false, nil
	}
	logs, err := raftboltdb.New(raftboltdb.Options{
		Path: path, BoltOptions: &bbolt.Options{Timeout: patience},
	})
	if err != nil {
		return false, fmt.Errorf("cluster: open Raft's log: %w", err)
	}
	defer func() { err = errors.Join(err, logs.Close()) }()
	// The term is enough to tell, and is there even where a snapshot has taken
	// the place of the whole log.
	return raft.HasExistingState(logs, logs, raft.NewDiscardSnapshotStore())
}
