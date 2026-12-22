package privatedir

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

func Prepare(path, purpose string) error {
	info, err := os.Lstat(path)
	switch {
	case err == nil:
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("%s directory %q must be a real directory", purpose, filepath.Base(path))
		}
		return nil
	case errors.Is(err, os.ErrNotExist):
		if err := os.MkdirAll(path, 0o700); err != nil {
			return fmt.Errorf("create %s directory: %w", purpose, err)
		}
		if err := os.Chmod(path, 0o700); err != nil {
			return fmt.Errorf("secure %s directory: %w", purpose, err)
		}
		return nil
	default:
		return fmt.Errorf("inspect %s directory: %w", purpose, err)
	}
}
