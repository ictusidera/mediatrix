package node

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ictusidera/mediatrix/internal/model"
)

func TestRPCErrorContract(t *testing.T) {
	provider, caller := pair(t)
	handler := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		switch r.URL.Path {
		case "/wait":
			<-r.Context().Done()
		case "/business":
			io.WriteString(w, `{"error":{"code":"handler_failed","message":"application"}}`)
		default:
			w.WriteHeader(503)
		}
	}))
	defer handler.Close()
	for _, path := range []string{"/fail", "/business", "/wait"} {
		register(t, provider, handler.URL+path, []string{caller.Info().PeerID})
		for _, n := range []*Node{provider, caller} {
			req := call()
			req.RequestID = path
			if path == "/wait" {
				req.TimeoutMS = 300
			}
			resp, err := n.Call(t.Context(), req)
			if path == "/business" {
				if err != nil || resp.Error == nil || resp.Error.Code != "handler_failed" {
					t.Fatal(resp, err)
				}
				continue
			}
			expected := "handler_failed"
			if path == "/wait" {
				expected = "timeout"
			}
			var sys *model.Error
			if !errors.As(err, &sys) || sys.Code != expected || !sys.OutcomeUnknown {
				t.Fatalf("%s: %v", path, err)
			}
		}
	}
	provider.Close()
	req := call()
	req.RequestID = "/fail"
	_, err := caller.Call(t.Context(), req)
	var sys *model.Error
	if !errors.As(err, &sys) || sys.Code != "conflict" || !sys.OutcomeUnknown {
		t.Fatal(err)
	}
}

func TestStaticRoutingAndReplicaFallback(t *testing.T) {
	a, aid := testConfig(t)
	b, bid := testConfig(t)
	c, cid := testConfig(t)
	a.Discovery, b.Discovery, c.Discovery = "static", "static", "static"
	a.DHTServer, b.DHTServer, c.DHTServer = false, false, false
	a.AllowedPeers = []string{cid.String()}
	b.AllowedPeers = []string{cid.String()}
	c.AllowedPeers = []string{aid.String(), bid.String()}
	c.ServiceProviders = map[string][]string{"service:echo": {bid.String()}}
	c.FileProviders = []string{aid.String(), bid.String()}
	first, second := startNode(t, a), startNode(t, b)
	c.Bootstrap = append(first.Info().Addrs, second.Info().Addrs...)
	reader := startNode(t, c)
	if reader.dht != nil {
		t.Fatal("static node created a DHT")
	}
	wrong := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("sent to unselected service")
		w.WriteHeader(500)
	}))
	defer wrong.Close()
	register(t, first, wrong.URL, []string{cid.String()})
	register(t, reader, wrong.URL, nil)
	if _, err := reader.Call(t.Context(), call()); err == nil {
		t.Fatal("used unlisted provider")
	}
	register(t, second, echoServer(t).URL, []string{cid.String()})
	if _, err := reader.Call(t.Context(), call()); err != nil {
		t.Fatal(err)
	}
	var key string
	for _, n := range []*Node{first, second} {
		f, err := n.Upload(t.Context(), strings.NewReader("healthy"))
		if err != nil {
			t.Fatal(err)
		}
		key = f.Key
		if err = n.SetFileAccess(t.Context(), key, []string{cid.String()}); err != nil {
			t.Fatal(err)
		}
	}
	digest, _ := model.FileDigest(key)
	corrupt := func(n *Node) {
		if err := os.WriteFile(filepath.Join(n.cfg.DataDir, "blobs", digest), []byte("damaged"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	corrupt(first)
	fetch := func() {
		if _, err := reader.Fetch(t.Context(), model.FetchRequest{Key: key}); err != nil {
			t.Fatal(err)
		}
		f, _, err := reader.OpenFile(t.Context(), key)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		data, err := io.ReadAll(f)
		if err != nil || string(data) != "healthy" {
			t.Fatal("bad replica")
		}
	}
	fetch()
	corrupt(reader)
	fetch()
}
