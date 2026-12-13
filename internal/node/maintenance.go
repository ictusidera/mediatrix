package node

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/ictusidera/mediatrix/internal/bundle"
	"github.com/ictusidera/mediatrix/internal/config"
	"github.com/ictusidera/mediatrix/internal/platform"
	"github.com/ictusidera/mediatrix/internal/store"
	"github.com/libp2p/go-libp2p/core/peer"
)

// Maintenance never starts listeners or publishes state to peers.
func Maintenance(ctx context.Context, c config.Config, mode string) (_ peer.ID, err error) {
	if err = c.Validate(); err != nil {
		return "", err
	}
	var s *store.Store
	l := c.Limits
	switch mode {
	case "init":
		entries, e := os.ReadDir(c.DataDir)
		if e != nil && !os.IsNotExist(e) {
			return "", e
		}
		if len(entries) > 0 {
			return "", errors.New("initialization requires an empty data_dir")
		}
		s, err = store.Open(c.DataDir, l.MaxFileBytes, l.MaxStoreBytes)
	case "migrate", "check", "prune-cache":
		s, err = store.Existing(c.DataDir, l.MaxFileBytes, l.MaxStoreBytes, mode == "check")
	default:
		return "", errors.New("unknown maintenance operation")
	}
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, s.Close()) }()
	key, err := loadIdentity(c.DataDir, mode == "init")
	if err != nil {
		return "", err
	}
	id, err := peer.IDFromPrivateKey(key)
	if err != nil {
		return "", err
	}
	if mode == "prune-cache" {
		if err = s.BindIdentity(id.String(), false); err != nil {
			return "", err
		}
		return id, s.PruneCache(ctx)
	}
	for _, info := range s.Files() {
		f, _, e := s.OpenFile(ctx, info.Key)
		if e != nil {
			return "", fmt.Errorf("checking %s: %w", info.Key, e)
		}
		if e = f.Close(); e != nil {
			return "", e
		}
	}
	if err = s.BindIdentity(id.String(), mode != "check"); err != nil {
		return "", err
	}
	if mode == "check" {
		t, e := openTransfers(c, true)
		if e != nil {
			return "", e
		}
		n := Node{transfers: t}
		for id, r := range t.jobs {
			if r.Job.Direction != "received" || r.Job.Status != "completed" {
				continue
			}
			for i := range r.Job.Files {
				f, _, e := n.TransferFile(ctx, bundle.Access{Operator: true}, id, i)
				if e != nil {
					return "", fmt.Errorf("checking transfer %s file %d: %w", id, i, e)
				}
				if e = f.Close(); e != nil {
					return "", e
				}
			}
		}
	}
	if mode != "check" {
		err = platform.SyncDirectory(c.DataDir)
	}
	return id, err
}
