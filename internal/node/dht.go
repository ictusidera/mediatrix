//go:build !nodht

package node

import (
	"context"
	"github.com/ictusidera/mediatrix/internal/config"
	dht "github.com/libp2p/go-libp2p-kad-dht"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/protocol"
)

func newDHT(nctx context.Context, h host.Host, cfg config.Config, allowed map[peer.ID]bool) (routing, error) {
	mode := dht.ModeClient
	if cfg.DHTServer {
		mode = dht.ModeServer
	}
	return dht.New(nctx, h, dht.Mode(mode), dht.ProtocolPrefix(protocol.ID("/mediatrix/"+cfg.Network)), dht.DisableValues(), dht.ProviderStore(newProviderStore(allowed, h.ID())), dht.QueryFilter(func(_ any, ai peer.AddrInfo) bool { return allowed[ai.ID] }), dht.RoutingTableFilter(func(_ any, p peer.ID) bool { return allowed[p] }))
}
