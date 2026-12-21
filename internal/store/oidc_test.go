package store_test

import (
	"errors"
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

func TestOIDCTokenLifetime(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "tokens.db")
	s, err := store.Open(ctx, path, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Millisecond)
	end := now.AddDate(0, 0, 90)
	secret, _, err := s.NewOIDCToken(ctx, "automation", store.Viewer, "oidc:admin", "Ada", now, end)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = store.Open(ctx, path, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	tok, err := s.TokenBySecret(ctx, secret, end.Add(-time.Millisecond))
	if err != nil || !tok.FixedRole || tok.OIDCSession != "" || tok.MakerName != "Ada" || tok.Role != store.Viewer {
		t.Fatal("token did not survive restart", err)
	}
	if _, err = s.TokenBySecret(ctx, secret, end); !errors.Is(err, store.ErrTokenExpired) {
		t.Fatalf("at expiry: %v", err)
	}
}
