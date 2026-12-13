//go:build nodht

package node

import (
	"context"
	"errors"
	"github.com/ictusidera/mediatrix/internal/config"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/peer"
)

func newDHT(nctx context.Context, h host.Host, cfg config.Config, allowed map[peer.ID]bool) (routing, error) {
	return nil, errors.New("this binary requires explicit static discovery")
}
