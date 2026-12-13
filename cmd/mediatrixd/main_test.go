package main

import (
	"context"
	"io"
	"log/slog"
	"testing"
)

func TestArgumentFailures(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, args := range [][]string{{}, {"--config", "/does/not/exist"}, {"unexpected"}, {"--token", "plaintext"}} {
		if err := serve(context.Background(), args, io.Discard, logger, func() {}); err == nil {
			t.Fatalf("bad arguments accepted: %v", args)
		}
	}
}
func TestVersion(t *testing.T) {
	if err := serve(context.Background(), []string{"--version"}, io.Discard, slog.Default(), func() {}); err != nil {
		t.Fatal(err)
	}
}
