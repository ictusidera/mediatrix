package node

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ictusidera/mediatrix/internal/bundle"
	"github.com/ictusidera/mediatrix/internal/config"
	"github.com/libp2p/go-libp2p/core/network"
)

func TestTransferFailureAndRetry(t *testing.T) {
	a, aid := testConfig(t)
	b, bid := testConfig(t)
	const dest = "service:documents"
	root := t.TempDir()
	a.AllowedPeers = []string{bid.String()}
	b.AllowedPeers = []string{aid.String()}
	a.TransferRoutes = map[string]config.TransferRoute{dest: {Peer: bid.String(), Root: root}}
	b.Inboxes = map[string][]string{dest: {aid.String()}}
	bn := startNode(t, b)
	a.Bootstrap = bn.Info().Addrs
	an := startNode(t, a)
	access := bundle.Access{Name: "app", SendTo: []string{dest}}
	admin := bundle.Access{Operator: true}
	req := bundle.Request{Destination: dest, RequestID: "one", Format: "tar", Files: []bundle.Source{{ID: "id", Path: "one"}}}
	wait := func(j bundle.Job, err error) bundle.Job {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(6 * time.Second); time.Now().Before(deadline); {
			j, err = an.Transfer(access, j.TransferID)
			if err != nil {
				t.Fatal(err)
			}
			if j.Status != "sending" && j.Status != "packing" {
				return j
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatal("job stalled")
		return j
	}
	put := func(data string) {
		if err := os.WriteFile(filepath.Join(root, "one"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := an.StartTransfer(bundle.Access{Name: "other"}, req); err == nil {
		t.Fatal("unauthorized transfer")
	}
	j := wait(an.StartTransfer(access, req))
	if j.Error != "packing_failed" {
		t.Fatal(j)
	}
	put("first")
	started := make(chan struct{})
	bn.host.SetStreamHandler(transferProtocol, func(s network.Stream) {
		defer s.Close()
		var m bundle.Manifest
		if readFrame(s, &m, 1<<20) != nil {
			return
		}
		close(started)
		io.Copy(io.Discard, s)
	})
	if _, err := an.TransferAction(access, j.TransferID, "retry"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(4 * time.Second):
		t.Fatal("not sent")
	}
	canceled := wait(an.TransferAction(access, j.TransferID, "cancel"))
	if canceled.Status != "canceled" {
		t.Fatal(canceled)
	}
	if _, err := an.Transfer(bundle.Access{Name: "other", SendTo: []string{dest}}, j.TransferID); err == nil {
		t.Fatal("other app accessed job")
	}
	put("changed")
	if r := wait(an.TransferAction(access, j.TransferID, "retry")); r.Error != "source_changed" {
		t.Fatal(r)
	}
	put("first")
	bn.host.SetStreamHandler(transferProtocol, bn.receiveTransfer)
	done := wait(an.TransferAction(access, j.TransferID, "retry"))
	if done.Status != "completed" {
		t.Fatal(done)
	}
	if len(bn.Transfers(admin)) != 1 {
		t.Fatal("wrong receipt count")
	}
	if _, _, err := bn.TransferFile(t.Context(), access, done.TransferID, 0); err == nil {
		t.Fatal("sender read inbox")
	}
	// Replaying an accepted manifest returns the existing receipt without a body.
	stream := func(m bundle.Manifest, want string) network.Stream {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		s, err := an.host.NewStream(ctx, bid, transferProtocol)
		if err != nil {
			t.Fatal(err)
		}
		s.SetDeadline(time.Now().Add(2 * time.Second))
		if err = writeFrame(s, m, 1<<20); err != nil {
			t.Fatal(err)
		}
		var reply transferReply
		if err = readFrame(s, &reply, 1<<20); err != nil || reply.Status != want {
			t.Fatal(reply, err)
		}
		return s
	}
	stream(done.Manifest, "completed").Close()
	m := done.Manifest
	m.Destination = "service:other"
	stream(m, "forbidden").Close()
	m.Destination = dest
	m.ArchiveSHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte("broken")))
	stream(m, "conflict").Close()
	m.TransferID = strings.Repeat("a", 64)
	m.ArchiveBytes = 6
	s := stream(m, "ready")
	s.Write([]byte("broken"))
	s.CloseWrite()
	var reply transferReply
	if err := readFrame(s, &reply, 1<<20); err != nil || reply.Status != "integrity" {
		t.Fatal(reply, err)
	}
	s.Close()
	if len(bn.Transfers(admin)) != 1 {
		t.Fatal("published broken bundle")
	}
	bn.Close()
	if _, err := Maintenance(t.Context(), b, "check"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(b.DataDir, "transfers", done.TransferID, bundle.Name(0))
	if err := os.WriteFile(path, []byte("wrong"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Maintenance(t.Context(), b, "check"); err == nil {
		t.Fatal("missed corrupt inbox")
	}

}

func TestTransferTimeoutAndInterruptedHistory(t *testing.T) {
	a, aid := testConfig(t)
	b, bid := testConfig(t)
	const dest = "service:documents"
	a.AllowedPeers = []string{bid.String()}
	b.AllowedPeers = []string{aid.String()}
	root := t.TempDir()
	a.TransferRoutes = map[string]config.TransferRoute{dest: {Peer: bid.String(), Root: root}}
	a.Limits.TransferSeconds = 1
	b.Inboxes = map[string][]string{dest: {aid.String()}}
	bn := startNode(t, b)
	a.Bootstrap = bn.Info().Addrs
	an := startNode(t, a)
	access := bundle.Access{Operator: true, Name: "operator"}
	req := bundle.Request{Destination: dest, RequestID: "timed", Format: "tar.zst", Files: []bundle.Source{{ID: "item", Path: "input"}}}
	if err := os.WriteFile(filepath.Join(root, "input"), []byte("some bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	// Accept a stream but never grant permission to send bytes.
	bn.host.SetStreamHandler(transferProtocol, func(s network.Stream) {
		defer s.Close()
		s.SetDeadline(time.Now().Add(5 * time.Second))
		io.Copy(io.Discard, s)
	})
	j, err := an.StartTransfer(access, req)
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(6 * time.Second); ; {
		j, err = an.Transfer(access, j.TransferID)
		if err != nil || time.Now().After(deadline) {
			t.Fatal(j, err)
		}
		if j.Status == "failed" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if j.Error != "timeout" || len(bn.Transfers(access)) != 0 {
		t.Fatal(j)
	}
	an.Close()
	// A process exit while sending leaves the last persisted record in sending.
	rec := an.transfers.jobs[j.TransferID]
	rec.Job.Status = "sending"
	if err = an.transfers.save(rec); err != nil {
		t.Fatal(err)
	}
	restarted := startNode(t, a)
	restored, err := restarted.Transfer(access, j.TransferID)
	if err != nil || restored.Status != "interrupted" {
		t.Fatal(restored, err)
	}
}
