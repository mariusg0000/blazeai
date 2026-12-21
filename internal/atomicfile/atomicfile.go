// Package atomicfile replaces files atomically so a process killed mid-write
// cannot leave truncated or corrupted content at the destination.
//
// WHAT:  Writes data to a temporary file in the destination directory, flushes
// it to stable storage, applies the destination permissions, and renames it
// over the target path.
// HOW:   The temporary file lives in the same directory as the target so the
// rename stays on one filesystem; it is removed on every error path. After the
// rename, the parent directory is fsynced so the rename itself is durable.
//
// The destination is replaced: an existing symlink at path is not followed but
// replaced by a regular file. The atomicity guarantee relies on same-directory
// POSIX rename semantics, which hold on the supported Linux platform.
package atomicfile

import (
	"fmt"
	"os"
	"path/filepath"
)

// Write atomically replaces path with data.
//
// WHAT:  Creates a temporary file next to path, writes all of data, fsyncs the
// file, sets it to perm, closes it, and renames it over path.
// WHY:   A direct write cut short by process death leaves unparseable state
// files that the application then treats as missing or invalid.
// HOW:   No fallback or retry is performed; every error is returned and no
// partial content becomes visible at path.
// PARAMS: path — destination file path; data — complete new file content;
//
//	perm — permissions applied to the destination file.
//
// RETURNS: error if creating, writing, syncing, chmodding, closing, renaming,
// or syncing the parent directory after the rename fails. A parent-directory
// sync error is returned after the rename has already been applied.
func Write(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return fmt.Errorf("cannot create temporary file for %s: %w", path, err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("cannot write temporary file for %s: %w", path, err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("cannot sync temporary file for %s: %w", path, err)
	}
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return fmt.Errorf("cannot set permissions on temporary file for %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("cannot close temporary file for %s: %w", path, err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("cannot rename temporary file to %s: %w", path, err)
	}
	dirFile, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("cannot sync parent directory after rename to %s: %w", path, err)
	}
	if err := dirFile.Sync(); err != nil {
		dirFile.Close()
		return fmt.Errorf("cannot sync parent directory after rename to %s: %w", path, err)
	}
	if err := dirFile.Close(); err != nil {
		return fmt.Errorf("cannot sync parent directory after rename to %s: %w", path, err)
	}
	return nil
}
