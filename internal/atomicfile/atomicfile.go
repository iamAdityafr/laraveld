// Package atomicfile replaces files whole: a reader sees the old content or
// the new, never a partly written file, and a failed write leaves the old
// file and no temporary file behind.
package atomicfile

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// Write replaces the file at path with data and permission perm. It writes a
// hidden temporary file next to path, syncs it and renames it into place.
func Write(path string, data []byte, perm fs.FileMode) error {
	temp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("create a temporary file for %s: %w", path, err)
	}

	err = fill(temp, data, perm)
	if err == nil {
		err = os.Rename(temp.Name(), path)
	}

	if err != nil {
		return errors.Join(fmt.Errorf("write %s: %w", path, err), discard(temp.Name()))
	}

	return nil
}

func fill(temp *os.File, data []byte, perm fs.FileMode) error {
	_, err := temp.Write(data)
	if err == nil {
		err = temp.Chmod(perm)
	}

	if err == nil {
		err = temp.Sync()
	}

	return errors.Join(err, temp.Close())
}

func discard(temp string) error {
	err := os.Remove(temp)
	if err != nil {
		return fmt.Errorf("remove the temporary file %s: %w", temp, err)
	}

	return nil
}
