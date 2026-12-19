//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

func withCompanionReservation(ctx context.Context, store string, serve func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// Keep the file in place so every process locks the same inode. The OS
	// releases the reservation when the process closes or terminates.
	lock, err := os.OpenFile(filepath.Join(store, "bridge-reservation"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return errors.New("an OptimusAI bridge is already serving this workspace")
		}
		return fmt.Errorf("reserve companion workspace: %w", err)
	}
	return serve()
}
