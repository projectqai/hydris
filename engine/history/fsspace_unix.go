//go:build unix

package history

import "syscall"

// fsSpace returns the size of the filesystem holding dir and the bytes
// available on it to an unprivileged user.
func fsSpace(dir string) (total, free uint64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, 0, err
	}
	bs := uint64(st.Bsize) //nolint:gosec,unconvert // Bsize is positive; int64 on linux
	return st.Blocks * bs, st.Bavail * bs, nil
}
