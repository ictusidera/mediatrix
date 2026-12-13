package node

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ictusidera/mediatrix/internal/config"
	"github.com/ictusidera/mediatrix/internal/model"
)

func TestHandlerMutualTLS(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.TLS.VerifiedChains) == 0 {
			t.Error("unauthenticated request")
		}
		io.WriteString(w, `{"result":42}`)
	}))
	server.TLS = &tls.Config{ClientCAs: pool, ClientAuth: tls.RequireAndVerifyClientCert}
	server.StartTLS()
	defer server.Close()
	dir := t.TempDir()
	write := func(name, kind string, data []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: data}), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	raw, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	policy := config.HandlerTLS{CA: write("root", "CERTIFICATE", server.Certificate().Raw), Cert: write("client", "CERTIFICATE", der), Key: write("key", "PRIVATE KEY", raw)}
	c, _ := testConfig(t)
	c.HandlerTLS = map[string]config.HandlerTLS{"service:echo": policy}
	n := startNode(t, c)
	if err = n.RegisterService(t.Context(), model.Service{Name: "service:echo", URL: strings.Replace(server.URL, "https", "http", 1)}); err == nil {
		t.Fatal("accepted plaintext")
	}
	register(t, n, server.URL, nil)
	resp, err := n.Call(t.Context(), call())
	if err != nil || string(resp.Result) != "42" {
		t.Fatal(resp, err)
	}
	n.Close()
	c.HandlerTLS = nil
	if bad, e := New(t.Context(), c, nil); e == nil {
		bad.Close()
		t.Fatal("silently removed TLS policy")
	}
	policy.CA = policy.Cert
	c.HandlerTLS = map[string]config.HandlerTLS{"service:echo": policy}
	n = startNode(t, c)
	req := call()
	req.RequestID = "different"
	if _, err = n.Call(t.Context(), req); err == nil {
		t.Fatal("untrusted handler accepted")
	}
}
