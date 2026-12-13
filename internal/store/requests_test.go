package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestRequestLimitAndExpiry(t *testing.T) {
	s := newStore(t, 100, 100)
	now := time.Now()
	reserve := func(id string) error { return s.reserve(t.Context(), "service:x", id, now, 100) }
	for i := range 100 {
		if err := reserve(fmt.Sprint(i)); err != nil {
			t.Fatal(err)
		}
	}
	if !errors.Is(reserve("x"), ErrJournalFull) {
		t.Fatal("evicted an unexpired ID")
	}
	if !errors.Is(reserve("0"), ErrDuplicate) {
		t.Fatal("forgot a live reservation")
	}
	now = now.Add(retention)
	for i := range 100 {
		if err := reserve(fmt.Sprint(i)); err != nil {
			t.Fatal(err)
		}
	}
	if !errors.Is(reserve("y"), ErrJournalFull) {
		t.Fatal("wrong count after cleanup")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if !errors.Is(s.Reserve(ctx, "service:x", "cancel"), context.Canceled) {
		t.Fatal("accepted canceled request")
	}
}

func TestProcessExitReleasesStoreWithoutLosingReservation(t *testing.T) {
	const env = "MEDIATRIX_TEST_CRASH_STORE"
	if dir := os.Getenv(env); dir != "" {
		s, err := Open(dir, 100, 100)
		if err != nil {
			t.Fatal(err)
		}
		if err = s.Reserve(t.Context(), "service:x", "op"); err != nil {
			t.Fatal(err)
		}
		os.Exit(42) // no Close or deferred cleanup
	}
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestProcessExitReleasesStoreWithoutLosingReservation$")
	cmd.Env = append(os.Environ(), env+"="+dir)
	if out, err := cmd.CombinedOutput(); err == nil || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 42 {
		t.Fatalf("child: %v %s", err, out)
	}
	s, err := Open(dir, 100, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if !errors.Is(s.Reserve(t.Context(), "service:x", "op"), ErrDuplicate) {
		t.Fatal("lost reservation")
	}
	if err = s.Reserve(t.Context(), "service:y", "op"); err != nil {
		t.Fatal(err)
	}
}

func TestExplicitLegacyMigrationKeepsJournal(t *testing.T) {
	s := newStore(t, 100, 100)
	if err := s.Reserve(t.Context(), "service:x", "before"); err != nil {
		t.Fatal(err)
	}
	if err := s.BindIdentity("test", false); err == nil {
		t.Fatal("implicitly migrated")
	}
	if err := s.BindIdentity("test", true); err != nil {
		t.Fatal(err)
	}
	s.Close()
	r, err := Open(s.dir, 100, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if err = r.BindIdentity("test", false); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(r.Reserve(t.Context(), "service:x", "before"), ErrDuplicate) {
		t.Fatal("lost pre-migration history")
	}
}

func TestIntentCompatibilityAndExpiry(t *testing.T) {
	s := newStore(t, 100, 100)
	now := time.Now()
	intent := Intent{}
	reserve := func(i *Intent) error { return s.reserveIntent(t.Context(), "service:a", "op", now, 10, i) }
	if err := reserve(nil); err != nil {
		t.Fatal(err)
	}
	if err := reserve(&intent); !errors.Is(err, ErrDuplicate) {
		t.Fatal("lost legacy reservation", err)
	}
	now = now.Add(retention)
	if err := reserve(&intent); err != nil {
		t.Fatal(err)
	}
	intent.Payload[0] = 1
	if err := reserve(&intent); !errors.Is(err, ErrMismatch) {
		t.Fatal(err)
	}
	intent.Principal[0] = 1
	if err := reserve(&intent); !errors.Is(err, ErrDuplicate) {
		t.Fatal("cross-app disclosure", err)
	}
	now = now.Add(retention)
	if err := reserve(&intent); err != nil {
		t.Fatal(err)
	}
}
