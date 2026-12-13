package node

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"net/url"
	"os"

	"github.com/ictusidera/mediatrix/internal/config"
	"github.com/ictusidera/mediatrix/internal/model"
	"github.com/ictusidera/mediatrix/internal/platform"
)

// Each service gets an isolated root pool, credential and connection pool.
// A missing policy must never make a registered HTTPS service use system trust.
func handlerClients(cfg config.Config) (map[string]*http.Client, error) {
	out := map[string]*http.Client{}
	for name, p := range cfg.HandlerTLS {
		fi, err := os.Lstat(p.Key)
		if err != nil || !fi.Mode().IsRegular() || !platform.PrivateMode(fi.Mode()) {
			return nil, errors.New("handler client key must be a private regular file")
		}
		pair, err := tls.LoadX509KeyPair(p.Cert, p.Key)
		if err != nil {
			return nil, err
		}
		roots := x509.NewCertPool()
		data, err := os.ReadFile(p.CA)
		if err != nil {
			return nil, err
		}
		if !roots.AppendCertsFromPEM(data) {
			return nil, errors.New("handler CA contains no certificates")
		}
		tr := handlerTransport(cfg)
		tr.TLSClientConfig = &tls.Config{RootCAs: roots, Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS13}
		out[name] = &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	return out, nil
}

func validateEndpoint(s model.Service, clients map[string]*http.Client) error {
	if err := validateService(s); err != nil {
		return err
	}
	u, _ := url.Parse(s.URL)
	if (u.Scheme == "https") != (clients[s.Name] != nil) {
		return errors.New("handler scheme must match service TLS policy")
	}
	return nil
}
