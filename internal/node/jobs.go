package node

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ictusidera/mediatrix/internal/bundle"
	"github.com/ictusidera/mediatrix/internal/config"
	"github.com/ictusidera/mediatrix/internal/model"
	"github.com/ictusidera/mediatrix/internal/platform"
)

const maxJobs = 1024
const maxEntries = 65536

func (t *transferState) entries() int {
	total := 0
	for _, r := range t.jobs {
		total += max(len(r.Request.Files), len(r.Job.Files))
	}
	return total
}

type jobRecord struct {
	Job     bundle.Job
	Owner   string
	Request bundle.Request
}
type transferState struct {
	mu        sync.Mutex
	dir       string
	jobs      map[string]jobRecord
	used      int64
	sending   string
	cancel    context.CancelFunc
	receiving int
}

func (t *transferState) path(id string) string { return filepath.Join(t.dir, id) }
func openTransfers(c config.Config, inspect bool) (*transferState, error) {
	t := &transferState{dir: filepath.Join(c.DataDir, "transfers"), jobs: make(map[string]jobRecord)}
	if inspect {
		if _, err := os.Lstat(t.dir); os.IsNotExist(err) {
			return t, nil
		}
	} else if len(c.TransferRoutes) == 0 && len(c.Inboxes) == 0 {
		return t, nil
	}
	if !inspect {
		if err := os.Mkdir(t.dir, 0700); err != nil && !os.IsExist(err) {
			return nil, err
		}
	}
	if fi, err := os.Lstat(t.dir); err != nil || !fi.IsDir() {
		return nil, errors.New("invalid transfers directory")
	}
	for _, route := range c.TransferRoutes {
		if inspect {
			break
		}
		info, err := os.Lstat(route.Root)
		if err != nil || !info.IsDir() {
			return nil, errors.New("invalid transfer source directory")
		}
		root, err := filepath.EvalSymlinks(route.Root)
		if err != nil {
			return nil, err
		}
		data, err := filepath.EvalSymlinks(c.DataDir)
		if err != nil {
			return nil, err
		}
		root, err = filepath.Abs(root)
		if err != nil {
			return nil, err
		}
		data, err = filepath.Abs(data)
		if err != nil {
			return nil, err
		}
		for _, pair := range [][2]string{{root, data}, {data, root}} {
			if rel, e := filepath.Rel(pair[0], pair[1]); e == nil && (rel == "." || filepath.IsLocal(rel)) {
				return nil, errors.New("transfer source overlaps data_dir")
			}
		}
	}
	entries, err := os.ReadDir(t.dir)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".stage-") {
			if inspect {
				continue
			}
			if err := os.RemoveAll(t.path(name)); err != nil {
				return nil, err
			}
			continue
		}
		id := strings.TrimSuffix(name, ".json")
		if !bundle.ValidHash(id) || entry.Type()&os.ModeSymlink != 0 || len(t.jobs) >= maxJobs {
			return nil, errors.New("invalid transfer history")
		}
		var rec jobRecord
		if entry.IsDir() {
			if name != id {
				return nil, errors.New("invalid inbox directory")
			}
			if err := readRecord(filepath.Join(t.path(name), "receipt.json"), &rec.Job); err != nil {
				return nil, err
			}
			if rec.Job.TransferID != id || rec.Job.Direction != "received" || (rec.Job.Status != "completed" && rec.Job.Status != "acknowledged") || !rec.Job.Manifest.Valid(1<<30, 1<<40) {
				return nil, errors.New("invalid transfer receipt")
			}
			if rec.Job.Status == "acknowledged" {
				if !inspect {
					if err := t.cleanup(rec.Job); err != nil {
						return nil, err
					}
				}
			} else {
				for i, entry := range rec.Job.Files {
					stat, err := os.Lstat(filepath.Join(t.path(id), bundle.Name(i)))
					if err != nil || !stat.Mode().IsRegular() || stat.Size() != entry.Size {
						return nil, errors.New("missing or damaged received file")
					}
				}
				t.used += rec.Job.Bytes
			}
		} else {
			if name != id+".json" {
				return nil, errors.New("invalid job file")
			}
			if err := readRecord(t.path(name), &rec); err != nil {
				return nil, err
			}
			if rec.Job.Direction != "sent" || len(rec.Request.Files) == 0 || len(rec.Request.Files) > bundle.MaxFiles ||
				rec.Request.Destination != rec.Job.Destination || rec.Request.Format != rec.Job.Format || !bundle.ValidFormat(rec.Job.Format) ||
				rec.Job.ArchiveSHA256 != "" && !rec.Job.Manifest.Valid(1<<30, 1<<40) {
				return nil, errors.New("invalid outbound job")
			}
			switch rec.Job.Status {
			case "packing", "sending":
				rec.Job.Status = "interrupted"
			case "failed", "completed", "canceled", "interrupted":
			default:
				return nil, errors.New("invalid transfer state")
			}
		}
		if rec.Job.TransferID != id || t.jobs[id].Job.TransferID != "" {
			return nil, errors.New("invalid transfer ID")
		}
		if t.entries()+max(len(rec.Request.Files), len(rec.Job.Files)) > maxEntries {
			return nil, errors.New("too many transfer entries")
		}
		t.jobs[id] = rec
	}
	return t, nil
}

// Receipt is committed before removal. A restart completes interrupted cleanup.
func (t *transferState) cleanup(j bundle.Job) error {
	for i := range j.Files {
		if err := os.Remove(filepath.Join(t.path(j.TransferID), bundle.Name(i))); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func readRecord(path string, dst any) error {
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > 48<<20 {
		return errors.New("invalid transfer record")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, dst)
}
func saveRecord(dir, name string, v any) error {
	f, err := os.CreateTemp(dir, ".stage-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(v)
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	if err = os.Rename(f.Name(), filepath.Join(dir, name)); err != nil {
		return err
	}
	return platform.SyncDirectory(dir)
}
func (t *transferState) save(rec jobRecord) error {
	if err := saveRecord(t.dir, rec.Job.TransferID+".json", rec); err != nil {
		return err
	}
	t.jobs[rec.Job.TransferID] = rec
	return nil
}
func canView(a bundle.Access, r jobRecord) bool {
	if a.Operator {
		return true
	}
	if r.Job.Direction == "sent" {
		return a.Name == r.Owner && slices.Contains(a.SendTo, r.Job.Destination)
	}
	return slices.Contains(a.ReceiveFrom, r.Job.Destination)
}

func (n *Node) Transfer(a bundle.Access, id string) (bundle.Job, error) {
	t := n.transfers
	t.mu.Lock()
	defer t.mu.Unlock()
	r, ok := t.jobs[id]
	if !ok || !canView(a, r) {
		return bundle.Job{}, model.Err("not_found", "transfer unavailable")
	}
	return r.Job, nil
}
func (n *Node) Transfers(a bundle.Access) []string {
	t := n.transfers
	t.mu.Lock()
	defer t.mu.Unlock()
	ids := []string{}
	for id, r := range t.jobs {
		if canView(a, r) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

func (n *Node) StartTransfer(a bundle.Access, req bundle.Request) (bundle.Job, error) {
	route, ok := n.cfg.TransferRoutes[req.Destination]
	if !ok || !a.Operator && !slices.Contains(a.SendTo, req.Destination) {
		return bundle.Job{}, model.Err("forbidden", "transfer destination not permitted")
	}
	if req.RequestID == "" || len(req.RequestID) > 128 || strings.ContainsAny(req.RequestID, "\x00\r\n") || !bundle.ValidFormat(req.Format) || len(req.Files) < 1 || len(req.Files) > bundle.MaxFiles {
		return bundle.Job{}, model.Err("invalid", "invalid request_id, format or file count")
	}
	seen := map[string]bool{}
	for _, f := range req.Files {
		if !bundle.ValidSource(f) || seen[f.ID] {
			return bundle.Job{}, model.Err("invalid", "invalid file or duplicate ID")
		}
		seen[f.ID] = true
	}
	id := fmt.Sprintf("%x", sha256.Sum256([]byte(n.host.ID().String()+"\x00"+a.Name+"\x00"+req.RequestID)))
	rec := jobRecord{Owner: a.Name, Request: req, Job: bundle.Job{Manifest: bundle.Manifest{TransferID: id, Destination: req.Destination, Format: req.Format}, Peer: route.Peer, Direction: "sent"}}
	t := n.transfers
	t.mu.Lock()
	defer t.mu.Unlock()
	if old, ok := t.jobs[id]; ok {
		if old.Owner != a.Name || !reflect.DeepEqual(req, old.Request) || old.Job.Peer != route.Peer {
			return bundle.Job{}, model.Err("conflict", "request_id already used with another transfer")
		}
		return old.Job, nil
	}
	if len(t.jobs) >= maxJobs || t.receiving > 0 && len(t.jobs) == maxJobs-1 || t.entries()+t.receiving+len(req.Files) > maxEntries {
		return bundle.Job{}, model.Err("busy", "transfer history full")
	}
	return n.launch(rec)
}
func (n *Node) TransferAction(a bundle.Access, id, action string) (bundle.Job, error) {
	n.lifecycle.Lock()
	if n.closing {
		n.lifecycle.Unlock()
		return bundle.Job{}, model.Err("unavailable", "shutting down")
	}
	n.active.Add(1)
	n.lifecycle.Unlock()
	defer n.active.Done()
	t := n.transfers
	t.mu.Lock()
	defer t.mu.Unlock()
	rec, ok := t.jobs[id]
	if ok && action == "ack" && rec.Job.Direction == "received" && canView(a, rec) {
		if rec.Job.Status == "completed" {
			rec.Job.Status = "acknowledged"
			if err := saveRecord(t.path(id), "receipt.json", rec.Job); err != nil {
				return bundle.Job{}, err
			}
			t.jobs[id] = rec
			t.used -= rec.Job.Bytes
		}
		if err := t.cleanup(rec.Job); err != nil {
			return bundle.Job{}, err
		}
		return rec.Job, nil
	}
	if !ok || rec.Job.Direction != "sent" || !canView(a, rec) {
		return bundle.Job{}, model.Err("not_found", "transfer unavailable")
	}
	switch action {
	case "cancel":
		if t.sending == id {
			t.cancel()
			return rec.Job, nil
		}
	case "retry":
		if rec.Job.Peer != n.cfg.TransferRoutes[rec.Job.Destination].Peer {
			return bundle.Job{}, model.Err("conflict", "destination changed")
		}
		if rec.Job.Status == "interrupted" || rec.Job.Status == "failed" || rec.Job.Status == "canceled" {
			return n.launch(rec)
		}
	}
	return bundle.Job{}, model.Err("conflict", "invalid transfer transition")
}

// Caller holds transferState.mu. Jobs outlive the local HTTP request.
func (n *Node) launch(rec jobRecord) (bundle.Job, error) {
	t := n.transfers
	n.lifecycle.Lock()
	defer n.lifecycle.Unlock()
	if n.closing || t.sending != "" || !n.enter() {
		return bundle.Job{}, model.Err("busy", "transfer sender occupied")
	}
	rec.Job.Status = "packing"
	rec.Job.Error = ""
	rec.Job.DurationMS = 0
	if err := t.save(rec); err != nil {
		n.leave()
		return bundle.Job{}, err
	}
	ctx, cancel := context.WithTimeout(n.ctx, time.Duration(n.cfg.Limits.TransferSeconds)*time.Second)
	t.sending, t.cancel = rec.Job.TransferID, cancel
	n.active.Add(1)
	go func(r jobRecord) {
		defer n.finishInbound()
		defer cancel()
		start := time.Now()
		err := n.sendTransfer(ctx, &r)
		r.Job.DurationMS = time.Since(start).Milliseconds()
		r.Job.Status = "completed"
		if err != nil {
			r.Job.Status = "failed"
			r.Job.Error = "transfer_failed"
			var api *model.Error
			if errors.As(err, &api) {
				r.Job.Error = api.Code
			}
			if deadline, ok := ctx.Deadline(); ctx.Err() != nil || ok && !time.Now().Before(deadline) {
				r.Job.Error = "timeout"
				if errors.Is(ctx.Err(), context.Canceled) {
					r.Job.Status = "canceled"
					r.Job.Error = "canceled"
				}
			}
		}
		t.mu.Lock()
		defer t.mu.Unlock()
		t.sending, t.cancel = "", nil
		if err := t.save(r); err != nil {
			r.Job.Status = "interrupted"
			r.Job.Error = "history_unavailable"
			t.jobs[r.Job.TransferID] = r
		}
		n.log.Info("transfer finished", "transfer_id", r.Job.TransferID, "status", r.Job.Status, "reason", r.Job.Error, "duration_ms", r.Job.DurationMS, "bytes", r.Job.Bytes, "archive_bytes", r.Job.ArchiveBytes)
	}(rec)
	return rec.Job, nil
}

func (n *Node) TransferFile(ctx context.Context, a bundle.Access, id string, index int) (io.ReadCloser, model.FileInfo, error) {
	j, err := n.Transfer(a, id)
	if err != nil || j.Direction != "received" || j.Status != "completed" || index < 0 || index >= len(j.Files) {
		return nil, model.FileInfo{}, model.Err("not_found", "file unavailable")
	}
	entry := j.Files[index]
	path := filepath.Join(n.transfers.path(id), bundle.Name(index))
	if stat, e := os.Lstat(path); e != nil || !stat.Mode().IsRegular() {
		return nil, model.FileInfo{}, model.Err("integrity", "invalid received file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, model.FileInfo{}, err
	}
	h := sha256.New()
	size, err := io.Copy(h, bundle.ContextReader{Ctx: ctx, R: io.LimitReader(f, entry.Size+1)})
	if err != nil || size != entry.Size || fmt.Sprintf("%x", h.Sum(nil)) != entry.SHA256 {
		f.Close()
		return nil, model.FileInfo{}, model.Err("integrity", "received file damaged")
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		f.Close()
		return nil, model.FileInfo{}, err
	}
	return f, model.FileInfo{Key: model.FileKey(entry.SHA256), Size: size}, nil
}
