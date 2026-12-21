package store_test

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/manasseh-fikadu/bield/internal/store"
)

func TestOIDCSession(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "session.db")
	open := func() *store.Store {
		t.Helper()
		s, err := store.Open(ctx, path, store.Options{})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open()
	save := func(value string, d time.Duration) {
		t.Helper()
		if err := s.SaveOIDC(ctx, "digest", []byte(value), time.Now().Add(d)); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want string) {
		t.Helper()
		data, err := s.LoadOIDC(ctx, "digest")
		if err != nil || string(data) != want {
			t.Fatalf("load = %q, %v, want %q", data, err, want)
		}
	}
	save("encrypted", time.Hour)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = open()
	defer func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	}()
	check("encrypted")
	save("rotated", time.Hour)
	check("rotated")
	if err := s.DeleteOIDC(ctx, "digest"); err != nil {
		t.Fatal(err)
	}
	check("")
	save("expired", -time.Hour)
	check("")
}
