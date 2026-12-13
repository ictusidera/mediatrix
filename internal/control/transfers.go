package control

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/ictusidera/mediatrix/internal/bundle"
	"github.com/ictusidera/mediatrix/internal/model"
)

type transferBackend interface {
	StartTransfer(bundle.Access, bundle.Request) (bundle.Job, error)
	Transfers(bundle.Access) []string
	Transfer(bundle.Access, string) (bundle.Job, error)
	TransferAction(bundle.Access, string, string) (bundle.Job, error)
	TransferFile(context.Context, bundle.Access, string, int) (io.ReadCloser, model.FileInfo, error)
}

func (s *Server) transfers(w http.ResponseWriter, r *http.Request, p *principal) {
	backend, ok := s.backend.(transferBackend)
	if !ok {
		writeError(w, model.Err("unavailable", "transfer backend unavailable"))
		return
	}
	a := bundle.Access{Name: p.name, Operator: p.operator, SendTo: p.policy.SendTo, ReceiveFrom: p.policy.ReceiveFrom}
	send := func(status int, j bundle.Job, err error) {
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, status, j)
	}
	if r.URL.Path == "/v1/transfers" {
		if !allowMethod(w, r, http.MethodGet, http.MethodPost) {
			return
		}
		if r.Method == http.MethodGet {
			if noBody(w, r) {
				writeJSON(w, http.StatusOK, backend.Transfers(a))
			}
			return
		}
		var req bundle.Request
		if !s.readJSON(w, r, &req) {
			return
		}
		job, err := backend.StartTransfer(a, req)
		send(http.StatusAccepted, job, err)
		return
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/v1/transfers/"), "/")
	id := parts[0]
	if !bundle.ValidHash(id) {
		writeError(w, model.Err("invalid", "invalid transfer ID"))
		return
	}
	if !noBody(w, r) {
		return
	}
	switch {
	case len(parts) == 1:
		if !allowMethod(w, r, http.MethodGet) {
			return
		}
		job, err := backend.Transfer(a, id)
		send(http.StatusOK, job, err)
	case len(parts) == 2 && (parts[1] == "cancel" || parts[1] == "retry" || parts[1] == "ack"):
		if !allowMethod(w, r, http.MethodPost) {
			return
		}
		if parts[1] == "ack" && !p.operator && !p.policy.Acknowledge {
			writeError(w, model.Err("forbidden", "acknowledgment not permitted"))
			return
		}
		job, err := backend.TransferAction(a, id, parts[1])
		status := http.StatusAccepted
		if parts[1] == "ack" {
			status = http.StatusOK
		}
		send(status, job, err)
	case len(parts) == 3 && parts[1] == "files":
		if !allowMethod(w, r, http.MethodGet) {
			return
		}
		index, err := strconv.Atoi(parts[2])
		if err != nil || index < 0 {
			writeError(w, model.Err("invalid", "invalid file index"))
			return
		}
		stream, info, err := backend.TransferFile(r.Context(), a, id, index)
		if err != nil {
			writeError(w, err)
			return
		}
		s.sendFile(w, r, stream, info, info.Key)
	default:
		writeError(w, model.Err("not_found", "unknown transfer endpoint"))
	}
}
