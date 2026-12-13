package node

import (
	"context"
	"crypto/sha256"
	"iter"
	"sort"
	"time"

	"github.com/ictusidera/mediatrix/internal/model"
	"github.com/ipfs/go-cid"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/multiformats/go-multihash"
)

type probeRequest struct {
	Key string `json:"key"`
}
type probeResponse struct {
	Available bool `json:"available"`
}

func (n *Node) keyCID(key string) cid.Cid {
	h := sha256.Sum256([]byte("mediatrix:v2:" + n.cfg.Network + ":" + key))
	mh, _ := multihash.Encode(h[:], multihash.SHA2_256)
	return cid.NewCidV1(cid.Raw, mh)
}
func (n *Node) available(key, caller string) bool {
	if svc, ok := n.store.GetService(key); ok {
		return caller == n.host.ID().String() || permits(svc.AllowedPeers, caller)
	}
	if f, ok := n.store.GetFile(key); ok {
		return caller == n.host.ID().String() || permits(f.AllowedPeers, caller)
	}
	return false
}
func (n *Node) handleProbe(s network.Stream) {
	if !n.startInbound(s) {
		return
	}
	defer n.finishInbound()
	defer s.Close()
	var r probeRequest
	if readFrame(s, &r, n.cfg.Limits.MaxJSONBytes) != nil {
		return
	}
	if model.ValidateService(r.Key) != nil {
		if _, e := model.FileDigest(r.Key); e != nil {
			return
		}
	}
	_ = writeFrame(s, probeResponse{Available: n.available(r.Key, s.Conn().RemotePeer().String())}, n.cfg.Limits.MaxJSONBytes)
}
func (n *Node) discoveryLoop() {
	defer n.wg.Done()
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	n.scheduleAnnounce()
	for {
		select {
		case <-n.ctx.Done():
			return
		case <-t.C:
		case <-n.announce:
		}
		ctx, cancel := context.WithTimeout(n.ctx, 10*time.Second)
		for _, ai := range n.known {
			if ctx.Err() != nil {
				break
			}
			if n.host.Network().Connectedness(ai.ID) != network.Connected {
				if err := n.host.Connect(ctx, ai); err != nil {
					n.log.Debug("bootstrap unavailable", "peer", ai.ID.String())
				}
			}
		}
		if err := n.dht.Bootstrap(ctx); err != nil {
			n.log.Warn("DHT bootstrap failed")
		}
		failed := 0
		// Provider records reveal key/provider metadata to trusted DHT routers.
		for _, svc := range n.store.Services() {
			if len(svc.AllowedPeers) > 0 && ctx.Err() == nil {
				if err := n.dht.Provide(ctx, n.keyCID(svc.Name), true); err != nil {
					failed++
				}
			}
		}
		for _, f := range n.store.Files() {
			if len(f.AllowedPeers) > 0 && ctx.Err() == nil {
				if err := n.dht.Provide(ctx, n.keyCID(f.Key), true); err != nil {
					failed++
				}
			}
		}
		if failed > 0 || ctx.Err() != nil {
			n.log.Warn("DHT advertisement incomplete", "failed", failed, "interrupted", ctx.Err() != nil)
		}
		cancel()
	}
}

// Probe lazily so a healthy first choice adds no wait for slower peers.
// Consumers may advance only when safe (never after starting an RPC write).
func (n *Node) providers(ctx context.Context, key string) iter.Seq[peer.AddrInfo] {
	return func(yield func(peer.AddrInfo) bool) {
		seen := map[peer.ID]bool{}
		try := func(ai peer.AddrInfo) bool {
			if ctx.Err() != nil {
				return false
			}
			if seen[ai.ID] || !n.allowed[ai.ID] || ai.ID == n.host.ID() {
				return true
			}
			seen[ai.ID] = true
			if !n.probe(ctx, ai, key) {
				return true
			}
			return yield(ai)
		}
		if n.cfg.Discovery == "static" {
			ids := n.cfg.ServiceProviders[key]
			if _, err := model.FileDigest(key); err == nil {
				ids = n.cfg.FileProviders
			}
			for _, raw := range ids {
				id, _ := peer.Decode(raw)
				if !try(n.host.Peerstore().PeerInfo(id)) {
					return
				}
			}
			return
		}
		peers := append([]peer.AddrInfo{}, n.known...)
		for _, id := range n.host.Network().Peers() {
			peers = append(peers, n.host.Peerstore().PeerInfo(id))
		}
		sort.Slice(peers, func(i, j int) bool { return peers[i].ID.String() < peers[j].ID.String() })
		for _, ai := range peers {
			if !try(ai) {
				return
			}
		}
		dc, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		for ai := range n.dht.FindProvidersAsync(dc, n.keyCID(key), 16) {
			if !try(ai) {
				return
			}
		}
	}
}
func (n *Node) probe(ctx context.Context, ai peer.AddrInfo, key string) bool {
	pc, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if n.host.Connect(pc, ai) != nil {
		return false
	}
	s, err := n.host.NewStream(network.WithAllowLimitedConn(pc, "mediatrix"), ai.ID, probeProtocol)
	if err != nil {
		return false
	}
	defer s.Close()
	stop := bindStream(pc, s)
	defer stop()
	var r probeResponse
	return writeFrame(s, probeRequest{Key: key}, n.cfg.Limits.MaxJSONBytes) == nil && readFrame(s, &r, n.cfg.Limits.MaxJSONBytes) == nil && r.Available
}
