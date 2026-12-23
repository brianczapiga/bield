package oidc

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

type grant struct {
	Subject, Nonce, Refresh         string
	Created, Deadline, AccessExpiry time.Time
	Claims                          map[string]any
	Stale                           bool
}

func providerError(err error) error {
	var e *oauth2.RetrieveError
	if !errors.As(err, &e) {
		if err.Error() == "oauth2: server response missing access_token" {
			return ErrConfiguration
		}
		return ErrTemporary
	}
	if e.Response.StatusCode >= 500 || e.Response.StatusCode == http.StatusTooManyRequests || e.Response.StatusCode == http.StatusRequestTimeout || e.ErrorCode == "temporarily_unavailable" || e.ErrorCode == "server_error" {
		return ErrTemporary
	}
	switch e.ErrorCode {
	case "invalid_client", "invalid_scope", "unauthorized_client", "invalid_request", "unsupported_grant_type":
		return ErrConfiguration
	}
	return ErrLoginRequired
}

func (s *Service) update(ctx context.Context, g *grant, tok *oauth2.Token) error {
	if strings.TrimSpace(tok.RefreshToken) == "" || strings.TrimSpace(tok.AccessToken) == "" || tok.Type() != "Bearer" || !tok.Expiry.After(s.now()) {
		return errGrant
	}
	raw := tok.Extra("id_token")
	if raw == nil {
		if g.Subject == "" || s.cfg.NeedsGroups() {
			return ErrLoginRequired
		}
		g.Stale = true
	} else {
		jwt, ok := raw.(string)
		if !ok {
			return ErrLoginRequired
		}
		id, err := s.verifier.Verify(ctx, jwt)
		if keysUnavailable(err) {
			return ErrTemporary
		}
		if err != nil || id.Issuer != s.cfg.Issuer || id.Subject == "" {
			return ErrLoginRequired
		}
		if g.Subject != "" && g.Subject != id.Subject {
			return ErrLoginRequired
		}
		if (g.Subject == "" || id.Nonce != "") && id.Nonce != g.Nonce {
			return ErrLoginRequired
		}
		g.Claims = nil
		if id.Claims(&g.Claims) != nil {
			return ErrLoginRequired
		}
		g.Subject = id.Subject
		g.Stale = false
	}
	g.Refresh = tok.RefreshToken
	g.AccessExpiry = tok.Expiry
	return nil
}

// keysUnavailable reports whether a token couldn't be checked because the
// provider's signing keys couldn't be fetched, which says nothing about the
// token. go-oidc renders remote key errors without preserving the cause.
func keysUnavailable(err error) bool {
	return err != nil && strings.HasPrefix(err.Error(), "failed to verify signature: fetching keys ")
}

// The subject is authenticated inside the encrypted record. Associated data
// also prevents moving a grant to another cookie, issuer or client.
func (s *Service) binding(key string) []byte {
	return []byte(key + "\x00" + s.cfg.Issuer + "\x00" + s.cfg.ClientID)
}

func (s *Service) save(ctx context.Context, key string, g grant) error {
	data, err := json.Marshal(g)
	if err != nil {
		return ErrTemporary
	}
	encrypted := s.aead.Seal(nil, nil, data, s.binding(key)) //nolint:gosec // NewGCMWithRandomNonce generates and prepends the nonce.
	if s.store.SaveOIDC(ctx, key, encrypted, g.Deadline) != nil {
		return ErrTemporary
	}
	return nil
}

func (s *Service) revoke(ctx context.Context, key string, reason error) error {
	if s.store.DeleteOIDC(ctx, key) != nil {
		return ErrTemporary
	}
	return reason
}

// Authenticate looks up the session identified by the browser cookie.
func (s *Service) Authenticate(r *http.Request) (Identity, error) {
	if id, ok := r.Context().Value(mcpIdentityKey{}).(Identity); ok {
		if (r.Method != http.MethodGet && id.Role != "admin") || !time.Now().Before(id.Expires) {
			return Identity{}, ErrDenied
		}
		return id, nil
	}
	c, err := r.Cookie(SessionCookie)
	if err != nil || c.Value == "" {
		return Identity{}, ErrLoginRequired
	}
	return s.Session(r.Context(), digest(c.Value))
}

// Session rechecks the issuing session for a browser or a delegated API token.
// The digest is internal and is never accepted as a browser credential.
// Lock stripes serialize refresh with logout. Always load under the lock.
func (s *Service) Session(parent context.Context, key string) (Identity, error) {
	if key == "" {
		return Identity{}, ErrLoginRequired
	}
	lock := &s.locks[key[0]]
	lock.Lock()
	defer lock.Unlock()
	ctx := oidc.ClientContext(parent, s.client)
	data, err := s.store.LoadOIDC(ctx, key)
	if err != nil {
		return Identity{}, ErrTemporary
	}
	if data == nil {
		return Identity{}, ErrLoginRequired
	}
	raw, err := s.aead.Open(nil, nil, data, s.binding(key))
	var g grant
	if err != nil || json.Unmarshal(raw, &g) != nil {
		return Identity{}, ErrLoginRequired
	}
	deadline := g.Created.Add(s.cfg.SessionTTL)
	if deadline.Before(g.Deadline) {
		g.Deadline = deadline
		if err := s.save(ctx, key, g); err != nil {
			return Identity{}, err
		}
	}
	if !s.now().Before(g.Deadline) || g.Stale && s.cfg.NeedsGroups() {
		return Identity{}, s.revoke(ctx, key, ErrLoginRequired)
	}
	if !s.now().Before(g.AccessExpiry) {
		if !s.available() {
			return Identity{}, ErrTemporary
		}
		// Finish persisting a rotated token even if the browser disconnects.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 35*time.Second)
		defer cancel()
		// oauth2 carries forward the old refresh token when the response omits it.
		tok, err := s.oauth.TokenSource(ctx, &oauth2.Token{RefreshToken: g.Refresh}).Token()
		if err != nil {
			err = providerError(err)
		} else {
			err = s.update(ctx, &g, tok)
		}
		if errors.Is(err, errGrant) {
			return Identity{}, ErrConfiguration
		}
		if errors.Is(err, ErrTemporary) || errors.Is(err, ErrConfiguration) {
			return Identity{}, err
		}
		if err != nil {
			return Identity{}, s.revoke(ctx, key, err)
		}
		if !s.now().Before(g.Deadline) {
			return Identity{}, s.revoke(ctx, key, ErrLoginRequired)
		}
		if err := s.save(ctx, key, g); err != nil {
			return Identity{}, err
		}
	}
	role := s.cfg.Role(g.Subject, g.Claims)
	if role == "" {
		return Identity{}, ErrDenied
	}
	name, _ := g.Claims["name"].(string)
	if name == "" {
		name, _ = g.Claims["email"].(string)
	}
	login := "oidc:" + digest(s.cfg.Issuer+"\x00"+g.Subject)
	return Identity{SessionKey: key, Login: login, Name: name, Role: role, Expires: g.Deadline}, nil
}

func (s *Service) Logout(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if c, err := r.Cookie(SessionCookie); err == nil {
		key := digest(c.Value)
		lock := &s.locks[key[0]]
		lock.Lock()
		defer lock.Unlock()
		if err := s.revoke(r.Context(), key, nil); err != nil {
			failure(w, err)
			return
		}
	}
	http.SetCookie(w, cookie(SessionCookie, "", time.Time{}))
	http.SetCookie(w, cookie(transactionCookie, "", time.Time{}))
	w.WriteHeader(http.StatusNoContent)
}
