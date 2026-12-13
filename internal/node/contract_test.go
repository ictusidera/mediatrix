package node

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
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
