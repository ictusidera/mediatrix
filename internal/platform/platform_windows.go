//go:build windows

package platform

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"golang.org/x/sys/windows/svc"
)

func ShutdownContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
}
func PrivateMode(mode os.FileMode) bool {
	return true // NTFS access is controlled by the service account DACL.
}

// Go's portable file API does not expose a supported Windows directory flush.
// Individual files are flushed before same-directory rename; see package docs.
func SyncDirectory(string) error { return nil }

// Run connects to the Service Control Manager only when launched by it.
func Run(start func(context.Context, func()) error) error {
	service, err := svc.IsWindowsService()
	if err != nil {
		return err
	}
	if !service {
		ctx, stop := ShutdownContext(context.Background())
		defer stop()
		return start(ctx, func() {})
	}
	return svc.Run("Mediatrix", serviceHandler(start))
}

type serviceHandler func(context.Context, func()) error

func (start serviceHandler) Execute(_ []string, commands <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	status <- svc.Status{State: svc.StartPending, WaitHint: 30000}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func(started chan struct{}) { done <- start(ctx, func() { close(started) }) }(ready)
	for {
		select {
		case <-ready:
			ready = nil
			status <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
		case command := <-commands:
			switch command.Cmd {
			case svc.Interrogate:
				status <- command.CurrentStatus
			case svc.Stop, svc.Shutdown:
				ready = nil
				status <- svc.Status{State: svc.StopPending, WaitHint: 15000}
				cancel()
			}
		case err := <-done:
			if err != nil {
				return true, 1
			}
			return false, 0
		}
	}
}
