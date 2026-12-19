package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Compare Git's changed paths and their contents. Including the contents
// distinguishes an edit to an already-dirty or untracked file from no work.
func workspaceChanges(ctx context.Context, directory, trackerPath string) map[string]string {
	git := func(args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = directory
		cmd.Env = append(cmd.Environ(), "GIT_OPTIONAL_LOCKS=0")
		return cmd.Output()
	}
	root, err := git("rev-parse", "--show-toplevel")
	if err != nil {
		return nil
	}
	info, err := git("status", "--porcelain=v1", "-z", "--untracked-files=all", "--no-renames", "--", ".")
	if err != nil {
		return nil
	}
	head, _ := git("rev-parse", "--verify", "HEAD")
	stamp := map[string]string{"": string(head)}
	excluded, _ := filepath.Abs(trackerPath)
	for _, entry := range strings.Split(string(info), "\x00") {
		if len(entry) < 4 {
			continue
		}
		if ctx.Err() != nil {
			return nil
		}
		name := entry[3:]
		path := filepath.Join(strings.TrimRight(string(root), "\r\n"), name)
		if path == excluded {
			continue
		}
		value, err := editedFileFingerprint(path)
		if err != nil {
			return nil
		}
		stamp[name] = entry[:2] + value
	}
	return stamp
}

func editedFileFingerprint(path string) (string, error) {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return "missing", nil
	}
	if err != nil {
		return "", err
	}
	mode := info.Mode().String()
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(path)
		return mode + target, err
	}
	if !info.Mode().IsRegular() {
		return mode, nil
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s:%x", mode, hash.Sum(nil)), nil
}
