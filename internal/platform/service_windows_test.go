package platform

import (
	"context"
	"testing"
	"time"

	"golang.org/x/sys/windows/svc"
)

func TestServiceLifecycle(t *testing.T) {
	commands := make(chan svc.ChangeRequest, 1)
	status := make(chan svc.Status, 4)
	done := make(chan uint32, 1)
	handler := serviceHandler(func(ctx context.Context, ready func()) error {
		ready()
		<-ctx.Done()
		return nil
	})
	go func() { _, code := handler.Execute(nil, commands, status); done <- code }()
	for _, state := range []svc.State{svc.StartPending, svc.Running, svc.StopPending} {
		select {
		case update := <-status:
			if update.State != state {
				t.Fatalf("state %v, want %v", update.State, state)
			}
			if state == svc.Running {
				commands <- svc.ChangeRequest{Cmd: svc.Stop}
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no transition to %v", state)
		}
	}
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("exit %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("service did not stop")
	}
}
