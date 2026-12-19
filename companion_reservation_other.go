//go:build !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd

package main

import (
	"context"
	"path/filepath"
)

func withCompanionReservation(ctx context.Context, store string, serve func() error) error {
	return withTrackerLock(ctx, filepath.Join(store, "bridge"), serve)
}
