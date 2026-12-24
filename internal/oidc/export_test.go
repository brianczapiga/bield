package oidc

import "context"

// WithMCPIdentity reproduces the context passed to a tool after token verification.
func WithMCPIdentity(ctx context.Context, id Identity) context.Context {
	return context.WithValue(ctx, mcpIdentityKey{}, id)
}
