//go:build !windows

package platform

import (
	"context"
	"os"
	"os/signal"
	"syscall"
)

func ShutdownContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
}
func PrivateMode(mode os.FileMode) bool {
	return mode.Perm()&0077 == 0
}

func SyncDirectory(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func Run(start func(context.Context, func()) error) error {
	ctx, stop := ShutdownContext(context.Background())
	defer stop()
	return start(ctx, func() {})
}
