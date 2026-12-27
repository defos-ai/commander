package fs

import (
	"context"
	"errors"
	"io"
	"os"
)

// CheckDirectory is a readiness check for a filesystem database root. It reads
// at most one entry, so its cost does not grow with saved records. A missing
// root is ready, as store listings treat it as empty; an unreadable one is not.
func CheckDirectory(ctx context.Context, path string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	directory, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer directory.Close()
	if _, err := directory.ReadDir(1); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return ctx.Err()
}
