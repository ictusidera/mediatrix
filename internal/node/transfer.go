package node

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"slices"
	"time"

	"github.com/ictusidera/mediatrix/internal/bundle"
	"github.com/ictusidera/mediatrix/internal/model"
	"github.com/ictusidera/mediatrix/internal/platform"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
)

const transferProtocol = "/mediatrix/transfer/1.0.0"

type transferReply struct {
	Status     string `json:"status"`
	TransferID string `json:"transfer_id"`
}

func (n *Node) sendTransfer(ctx context.Context, rec *jobRecord) error {
	t, l := n.transfers, n.cfg.Limits
	j := &rec.Job
	file, err := os.CreateTemp(t.dir, ".stage-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	root, err := os.OpenRoot(n.cfg.TransferRoutes[j.Destination].Root)
	if err != nil {
		return model.Err("source_unavailable", "cannot open root")
	}
	defer root.Close()
	m := bundle.Manifest{Destination: j.Destination, TransferID: j.TransferID, Format: j.Format}
	if err = bundle.Pack(ctx, root, file, &m, rec.Request.Files, l.MaxFileBytes, l.MaxTransferBytes); err != nil {
		return model.Err("packing_failed", "cannot pack files")
	}
	if j.ArchiveSHA256 != "" && !reflect.DeepEqual(m, j.Manifest) {
		return model.Err("source_changed", "retry requires the original input")
	}
	data, err := json.Marshal(m)
	if err != nil || int64(len(data)) > l.MaxJSONBytes {
		return model.Err("too_large", "manifest exceeds frame limit")
	}
	if _, err = file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	j.Manifest = m
	j.Status = "sending"
	t.mu.Lock()
	err = t.save(*rec)
	t.mu.Unlock()
	if err != nil {
		return err
	}
	id, err := peer.Decode(j.Peer)
	if err != nil {
		return err
	}
	s, err := n.host.NewStream(network.WithAllowLimitedConn(ctx, "mediatrix"), id, transferProtocol)
	if err != nil {
		return model.Err("unavailable", "cannot connect")
	}
	defer s.Close()
	stop := bindStream(ctx, s)
	defer stop()
	if err = writeFrame(s, m, l.MaxJSONBytes); err != nil {
		return err
	}
	read := func() (string, error) {
		var reply transferReply
		if err := readFrame(s, &reply, l.MaxJSONBytes); err != nil {
			return "", err
		}
		if reply.TransferID != m.TransferID {
			return "", errors.New("wrong receipt")
		}
		switch reply.Status {
		case "ready", "completed":
			return reply.Status, nil
		case "forbidden", "conflict", "busy", "too_large", "integrity":
			return "", model.Err(reply.Status, "receiver rejected transfer")
		default:
			return "", errors.New("invalid receiver reply")
		}
	}
	status, err := read()
	if err != nil || status == "completed" {
		return err
	}
	if _, err = io.CopyN(s, file, m.ArchiveBytes); err != nil {
		return err
	}
	if err = s.CloseWrite(); err != nil {
		return err
	}
	status, err = read()
	if err != nil {
		return err
	}
	if status != "completed" {
		return errors.New("missing receipt")
	}
	return nil
}

func (n *Node) receiveTransfer(s network.Stream) {
	if !n.startInbound(s) {
		return
	}
	defer n.finishInbound()
	defer s.Close()
	t, l := n.transfers, n.cfg.Limits
	start := time.Now()
	var m bundle.Manifest
	if readFrame(s, &m, l.MaxJSONBytes) != nil || !bundle.ValidHash(m.TransferID) {
		_ = s.Reset()
		return
	}
	reply := func(status string) error { return writeFrame(s, transferReply{status, m.TransferID}, l.MaxJSONBytes) }
	remote := s.Conn().RemotePeer().String()
	if !slices.Contains(n.cfg.Inboxes[m.Destination], remote) {
		reply("forbidden")
		return
	}
	if !m.Valid(l.MaxFileBytes, l.MaxTransferBytes) {
		reply("too_large")
		return
	}
	t.mu.Lock()
	if r, ok := t.jobs[m.TransferID]; ok {
		t.mu.Unlock()
		if r.Job.Direction == "received" && remote == r.Job.Peer && reflect.DeepEqual(r.Job.Manifest, m) {
			reply("completed")
		} else {
			reply("conflict")
		}
		return
	}
	if t.receiving > 0 || len(t.jobs) >= maxJobs || t.entries()+len(m.Files) > maxEntries {
		t.mu.Unlock()
		reply("busy")
		return
	}
	if m.Bytes > l.MaxInboxBytes-t.used {
		t.mu.Unlock()
		reply("too_large")
		return
	}
	t.receiving = len(m.Files)
	t.mu.Unlock()
	defer func() { t.mu.Lock(); t.receiving = 0; t.mu.Unlock() }()
	ctx, cancel := context.WithTimeout(n.ctx, time.Duration(l.TransferSeconds)*time.Second)
	defer cancel()
	stop := bindStream(ctx, s)
	defer stop()
	tmp, err := os.CreateTemp(t.dir, ".stage-")
	if err != nil {
		return
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	if reply("ready") != nil {
		return
	}
	digest := sha256.New()
	exact := &exactReader{r: s, remaining: m.ArchiveBytes}
	if _, err = io.Copy(io.MultiWriter(tmp, digest), exact); err != nil || fmt.Sprintf("%x", digest.Sum(nil)) != m.ArchiveSHA256 {
		reply("integrity")
		return
	}
	if _, err = tmp.Seek(0, io.SeekStart); err != nil {
		return
	}
	dir, err := os.MkdirTemp(t.dir, ".stage-")
	if err != nil {
		return
	}
	defer os.RemoveAll(dir)
	if err = bundle.Unpack(ctx, tmp, dir, m, l.MaxFileBytes, l.MaxTransferBytes); err != nil {
		reply("integrity")
		return
	}
	job := bundle.Job{Manifest: m, Direction: "received", Peer: remote, Status: "completed", DurationMS: time.Since(start).Milliseconds()}
	if err = saveRecord(dir, "receipt.json", job); err != nil {
		return
	}
	// The complete directory and receipt become visible together.
	t.mu.Lock()
	_, exists := t.jobs[m.TransferID]
	if exists || len(t.jobs) >= maxJobs || ctx.Err() != nil {
		t.mu.Unlock()
		reply("busy")
		return
	}
	err = os.Rename(dir, t.path(m.TransferID))
	if err == nil {
		t.jobs[m.TransferID] = jobRecord{Job: job}
		t.used += m.Bytes
	}
	t.mu.Unlock()
	if err != nil {
		return
	}
	if err = platform.SyncDirectory(t.dir); err != nil {
		n.log.Error("receipt directory sync failed", "transfer_id", m.TransferID)
		return
	}
	n.log.Info("transfer received", "transfer_id", m.TransferID, "bytes", m.Bytes, "archive_bytes", m.ArchiveBytes, "duration_ms", job.DurationMS)
	reply("completed")
}
