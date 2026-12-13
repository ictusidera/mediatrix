package node

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/ictusidera/mediatrix/internal/model"
	"github.com/ictusidera/mediatrix/internal/store"
	"github.com/libp2p/go-libp2p/core/network"
)

// A peer can return either an application response or a daemon fault.
// Application-defined error codes never select HTTP status.
type rpcReply struct {
	model.CallResponse
	Fault *model.Error `json:"fault,omitempty"`
}

func conflict() *model.Error {
	return &model.Error{Code: "conflict", Message: "request ID already used; check the original outcome", OutcomeUnknown: true}
}

func (n *Node) Call(ctx context.Context, req model.CallRequest) (model.CallResponse, error) {
	response := model.CallResponse{RequestID: req.RequestID}
	if err := validateCall(req); err != nil {
		return response, model.Err("invalid", err.Error())
	}
	explicitID := req.RequestID != ""
	if !explicitID {
		var id [16]byte
		if _, err := rand.Read(id[:]); err != nil {
			return response, err
		}
		req.RequestID = hex.EncodeToString(id[:])
		response.RequestID = req.RequestID
	}
	if !n.enter() {
		return response, model.Err("busy", "node concurrency limit reached")
	}
	defer n.leave()
	ctx, cancel := n.bounded(ctx, req.TimeoutMS)
	defer cancel()
	stop := context.AfterFunc(n.ctx, cancel)
	defer stop()
	var intent store.Intent
	// A timeout adjustment or a different route does not change the operation.
	// JSON marshaling compacts whitespace without converting numbers to floats.
	journal := func(commit bool) error {
		if !explicitID {
			return ctx.Err()
		}
		var err error
		if commit {
			err = n.store.ReserveIntent(ctx, req.Service, req.RequestID, intent)
		} else {
			err = n.store.CheckIntent(req.Service, req.RequestID, intent)
		}
		switch {
		case errors.Is(err, store.ErrMismatch):
			return &model.Error{Code: "request_mismatch", Message: "request ID already used with different method or params", OutcomeUnknown: true}
		case errors.Is(err, store.ErrDuplicate):
			return conflict()
		case errors.Is(err, store.ErrJournalFull):
			return model.Err("busy", "request history full")
		case err != nil:
			if ctx.Err() != nil {
				return timeoutError(ctx.Err(), false)
			}
			n.log.Error("cannot reserve request", "error", err)
			return model.Err("unavailable", "request history unavailable")
		}
		if ctx.Err() != nil {
			return timeoutError(ctx.Err(), commit)
		}
		return nil
	}
	if explicitID {
		body, err := json.Marshal([]any{req.Method, req.Params})
		if err != nil {
			return response, model.Err("invalid", "invalid request")
		}
		intent = store.Intent{Principal: sha256.Sum256([]byte(req.Application)), Payload: sha256.Sum256(body)}
		if err := journal(false); err != nil {
			return response, err
		}
	}
	if _, ok := n.store.GetService(req.Service); ok && len(n.cfg.ServiceProviders[req.Service]) == 0 {
		if err := journal(true); err != nil {
			return response, err
		}
		return n.invoke(ctx, n.host.ID().String(), req)
	}
	providers := n.providers(ctx, req.Service)
	for p := range providers {
		if err := ctx.Err(); err != nil {
			return response, timeoutError(err, false)
		}
		s, err := n.host.NewStream(network.WithAllowLimitedConn(ctx, "mediatrix"), p.ID, rpcProtocol)
		if err != nil {
			continue
		}
		d, _ := ctx.Deadline()
		req.TimeoutMS = max(1, time.Until(d).Milliseconds())
		b, e := json.Marshal(req)
		if e != nil || int64(len(b)) > n.cfg.Limits.MaxJSONBytes {
			_ = s.Reset()
			return response, model.Err("too_large", "RPC request exceeds frame limit")
		}
		if err := journal(true); err != nil {
			_ = s.Reset()
			return response, err
		}
		// Leave a small response budget for returning a provider timeout.
		remaining := time.Until(d)
		req.TimeoutMS = max(1, (remaining - min(remaining/10, 30*time.Millisecond)).Milliseconds())
		unbind := bindStream(ctx, s)
		// From this point the peer may have received/started the request. No retry.
		var reply rpcReply
		err = writeFrame(s, req, n.cfg.Limits.MaxJSONBytes)
		if err == nil {
			err = readFrame(s, &reply, n.cfg.Limits.MaxJSONBytes)
		}
		unbind()
		_ = s.Close()
		if err != nil {
			cause := ctx.Err()
			if cause == nil && !time.Now().Before(d) {
				cause = context.DeadlineExceeded
			}
			return model.CallResponse{RequestID: req.RequestID}, timeoutError(cause, true)
		}
		response = reply.CallResponse
		if reply.Fault != nil && response.RequestID == req.RequestID && len(response.Result) == 0 && response.Error == nil {
			return response, reply.Fault
		}
		if reply.Fault != nil || response.RequestID != req.RequestID || (len(response.Result) == 0) == (response.Error == nil) {
			return model.CallResponse{RequestID: req.RequestID}, &model.Error{Code: "outcome_unknown", Message: "invalid peer response; execution may have occurred", OutcomeUnknown: true}
		}
		return response, nil
	}
	if ctx.Err() != nil {
		return response, timeoutError(ctx.Err(), false)
	}
	return response, model.Err("not_found", "no reachable authorized provider")
}
func timeoutError(err error, sent bool) *model.Error {
	code, msg := "unavailable", "provider unavailable"
	if errors.Is(err, context.DeadlineExceeded) {
		code, msg = "timeout", "operation deadline exceeded"
	} else if errors.Is(err, context.Canceled) {
		code, msg = "canceled", "operation canceled"
	} else if sent {
		code, msg = "outcome_unknown", "response lost; execution may have occurred"
	}
	return &model.Error{Code: code, Message: msg, OutcomeUnknown: sent}
}
func (n *Node) handleRPC(s network.Stream) {
	if !n.startInbound(s) {
		return
	}
	defer n.finishInbound()
	defer s.Close()
	var req model.CallRequest
	if err := readFrame(s, &req, n.cfg.Limits.MaxJSONBytes); err != nil {
		_ = s.Reset()
		return
	}
	if err := validateCall(req); err != nil {
		_ = writeFrame(s, rpcReply{CallResponse: model.CallResponse{RequestID: req.RequestID}, Fault: model.Err("invalid", "invalid request")}, n.cfg.Limits.MaxJSONBytes)
		return
	}
	ctx, cancel := n.bounded(n.ctx, req.TimeoutMS)
	defer cancel()
	// startInbound already bounds stream I/O. Keep the stream writable for a timeout reply.
	stop := bindStream(n.ctx, s)
	defer stop()
	// The caller keeps its write side open. EOF/reset/extra bytes cancel work.
	go func() { var b [1]byte; _, _ = s.Read(b[:]); cancel() }()
	start := time.Now()
	resp, err := n.invoke(ctx, s.Conn().RemotePeer().String(), req)
	reply := rpcReply{CallResponse: resp}
	if err != nil {
		var typed *model.Error
		if errors.As(err, &typed) {
			reply.Fault = typed
		} else {
			reply.Fault = &model.Error{Code: "internal", Message: "handler failed", OutcomeUnknown: true}
		}
		reply.CallResponse = model.CallResponse{RequestID: req.RequestID}
	}
	n.log.Info("rpc finished", "peer", s.Conn().RemotePeer().String(), "request_id", req.RequestID, "duration_ms", time.Since(start).Milliseconds(), "success", err == nil && resp.Error == nil)
	if err := writeFrame(s, reply, n.cfg.Limits.MaxJSONBytes); err != nil {
		_ = s.Reset()
	}
}
