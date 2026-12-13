//go:build !nodht

package node

import (
	"context"
	"github.com/ictusidera/mediatrix/internal/config"
	dht "github.com/libp2p/go-libp2p-kad-dht"
	"testing"
	"time"
)

func TestDHTDiscoveryThroughManagedRouter(t *testing.T) {
	a, aid := testConfig(t)
	b, bid := testConfig(t)
	r, rid := testConfig(t)
	for _, c := range []*config.Config{&a, &b, &r} {
		c.Discovery = "dht"
		c.DHTServer = true
	}
	a.AllowedPeers = []string{bid.String(), rid.String()}
	b.AllowedPeers = []string{aid.String(), rid.String()}
	r.AllowedPeers = []string{aid.String(), bid.String()}
	router := startNode(t, r)
	a.Bootstrap = router.Info().Addrs
	b.Bootstrap = router.Info().Addrs
	an := startNode(t, a)
	bn := startNode(t, b)
	srv := echoServer(t)
	register(t, an, srv.URL, []string{bid.String()})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for an.dht.(*dht.IpfsDHT).RoutingTable().Size() == 0 || bn.dht.(*dht.IpfsDHT).RoutingTable().Size() == 0 {
		select {
		case <-ctx.Done():
			t.Fatal("DHT routing never ready")
		case <-time.After(10 * time.Millisecond):
		}
	}
	if e := an.dht.Provide(ctx, an.keyCID("service:echo"), true); e != nil {
		t.Fatal(e)
	}
	// Provide sends an asynchronous message. Wait for the router (not the
	// caller) to receive it before exercising lookup and a single RPC.
	for {
		records, err := router.dht.(*dht.IpfsDHT).ProviderStore().GetProviders(ctx, an.keyCID("service:echo").Hash())
		if err != nil {
			t.Fatal(err)
		}
		if len(records) > 0 && records[0].ID == aid {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("router never received advertisement")
		case <-time.After(10 * time.Millisecond):
		}
	}
	resp, e := bn.Call(ctx, call())
	if e != nil || resp.Error != nil {
		t.Fatalf("DHT call failed: %+v %v", resp, e)
	}
}
