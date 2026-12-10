// Package viewer says who a request, or other work, is for.
package viewer

import "context"

const (
	Owner    int64 = 1  // friends are numbered from 2
	Stranger int64 = -1 // anyone not signed in; sees a limited version of what the owner sees
)

type key struct{}

// As says who ctx is for.
func As(ctx context.Context, user int64) context.Context {
	return context.WithValue(ctx, key{}, user)
}

// ID is who ctx is for, or 0, who can't see anything, if nobody said.
func ID(ctx context.Context) int64 {
	user, _ := ctx.Value(key{}).(int64)
	return user
}

// IsOwner reports whether ctx is the owner's.
func IsOwner(ctx context.Context) bool { return ID(ctx) == Owner }

// Reader is whose feeds to show: strangers see the owner's.
func Reader(ctx context.Context) int64 {
	if v := ID(ctx); v != Stranger {
		return v
	}
	return Owner
}
