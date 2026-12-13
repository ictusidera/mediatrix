package store

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"time"

	bolt "go.etcd.io/bbolt"
)

// The database also holds the exclusive OS lock for the data directory.
// Never unlink an open database. The OS releases the lock on process exit.
func openRequests(dir string, inspect bool) (*bolt.DB, error) {
	path := filepath.Join(dir, "requests.db")
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() || info.Size() == 0 {
			return nil, errors.New("invalid request database")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	db, err := bolt.Open(path, 0600, &bolt.Options{ReadOnly: inspect, Timeout: 100 * time.Millisecond})
	if errors.Is(err, bolt.ErrTimeout) {
		return nil, ErrLocked
	}
	return db, err
}

var (
	ErrDuplicate   = errors.New("request already reserved")
	ErrJournalFull = errors.New("request history full")
	requests       = []byte("requests-v1")
	expires        = []byte("expiry-v1")
)

const (
	retention   = 24 * time.Hour
	maxRequests = 1_000_000
)

// Reserve records intent before crossing the dispatch boundary. Even an
// ambiguous outcome keeps the reservation. Never store parameters or results.
func (s *Store) Reserve(ctx context.Context, service, id string) error {
	return s.reserve(ctx, service, id, time.Now(), maxRequests)
}

func (s *Store) reserve(ctx context.Context, service, id string, now time.Time, limit uint64) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return ErrClosed
	}
	key := sha256.Sum256([]byte(service + "\x00" + id))
	return s.db.Update(func(tx *bolt.Tx) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		byID, err := tx.CreateBucketIfNotExists(requests)
		if err != nil {
			return err
		}
		byTime, err := tx.CreateBucketIfNotExists(expires)
		if err != nil {
			return err
		}

		// Expiry keys sort by timestamp. Bound cleanup work per new request.
		count := byID.Sequence()
		cursor := byTime.Cursor()
		for range 64 {
			k, _ := cursor.First()
			if k == nil {
				break
			}
			if len(k) != 8+sha256.Size || count == 0 {
				return errors.New("invalid request index")
			}
			if int64(binary.BigEndian.Uint64(k)) > now.UnixMilli() {
				break
			}
			if err := byID.Delete(k[8:]); err != nil {
				return err
			}
			if err := cursor.Delete(); err != nil {
				return err
			}
			count--
		}
		if previous := byID.Get(key[:]); previous != nil {
			if len(previous) != 8 {
				return errors.New("invalid request timestamp")
			}
			if int64(binary.BigEndian.Uint64(previous)) > now.UnixMilli() {
				return ErrDuplicate
			}
			// This key expired but may be behind the current cleanup batch.
			if err := byTime.Delete(append(previous[:8:8], key[:]...)); err != nil {
				return err
			}
			count--
		}
		if count >= limit {
			return ErrJournalFull
		}
		expiry := binary.BigEndian.AppendUint64(nil, uint64(now.Add(retention).UnixMilli()))
		if err := byID.Put(key[:], expiry); err != nil {
			return err
		}
		if err := byTime.Put(append(expiry, key[:]...), []byte{1}); err != nil {
			return err
		}
		return byID.SetSequence(count + 1)
	})
}

// BindIdentity links the registry and journal to the key. Only explicit
// initialization or migration may fill a missing binding. A repeat after an
// interrupted migration must agree with the already committed half.
func (s *Store) BindIdentity(id string, migrate bool) error {
	if id == "" || s.peerID != "" && s.peerID != id {
		return errors.New("registry identity mismatch")
	}
	meta, key := []byte("store-v1"), []byte("peer")
	check := func(tx *bolt.Tx) error {
		b := tx.Bucket(meta)
		if b != nil {
			if string(b.Get(key)) != id {
				return errors.New("journal identity mismatch")
			}
			return nil
		}
		if !migrate || s.peerID != "" {
			return errors.New("missing journal binding: verify the backup or migrate a legacy store")
		}
		b, err := tx.CreateBucket(meta)
		if err != nil {
			return err
		}
		return b.Put(key, []byte(id))
	}
	if !migrate {
		if s.peerID == "" {
			return errors.New("missing registry binding: verify the backup or use --migrate on a legacy store")
		}
		return s.db.View(check)
	}
	if err := s.db.Update(check); err != nil {
		return err
	}
	if s.peerID == "" {
		s.peerID = id
		return s.persist(s.services, s.files)
	}
	return nil
}

// Reserved is an early diagnostic only. Reserve must still arbitrate callers
// atomically immediately before dispatch.
func (s *Store) Reserved(service, id string) (bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return false, ErrClosed
	}
	key := sha256.Sum256([]byte(service + "\x00" + id))
	var found bool
	err := s.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket(requests)
		if b == nil {
			return nil
		}
		v := b.Get(key[:])
		if v == nil {
			return nil
		}
		if len(v) != 8 {
			return errors.New("invalid reservation timestamp")
		}
		found = int64(binary.BigEndian.Uint64(v)) > time.Now().UnixMilli()
		return nil
	})
	return found, err
}
