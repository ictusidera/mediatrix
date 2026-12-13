package store

import (
	"context"
	"errors"
	"os"

	"github.com/ictusidera/mediatrix/internal/model"
	"github.com/ictusidera/mediatrix/internal/platform"
	bolt "go.etcd.io/bbolt"
)

// Usage avoids copying and sorting the whole registry for an operator poll.
func (s *Store) Usage(info *model.NodeInfo) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	info.Files, info.Services = len(s.files), len(s.services)
	info.StoreBytes, info.StoreLimit = s.total, s.maxStore
	info.CacheBytes = 0
	for _, f := range s.files {
		if f.Cache {
			info.CacheBytes += f.Size
		}
	}
	info.ReservationLimit = maxRequests
	if !s.closed {
		_ = s.db.View(func(tx *bolt.Tx) error {
			if b := tx.Bucket(requests); b != nil {
				info.Reservations = b.Sequence()
			}
			return nil
		})
	}
}

// PruneCache is for offline use under the exclusive store lock. Delete only
// disposable data first. If interrupted, Open ignores missing cache entries,
// while an orphan with unknown provenance still stops startup.
func (s *Store) PruneCache(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	for key, info := range s.files {
		if !info.Cache || len(info.AllowedPeers) != 0 {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := os.Remove(s.blobPath(key)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		delete(s.files, key)
		s.total -= info.Size
	}
	if err := platform.SyncDirectory(s.blobs); err != nil {
		return err
	}
	return s.persist(s.services, s.files)
}
