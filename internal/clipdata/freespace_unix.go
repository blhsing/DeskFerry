//go:build darwin || linux

package clipdata

import "syscall"

// FreeSpace is the number of bytes this user may still write on dir's volume.
func FreeSpace(dir string) (int64, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(dir, &stat); err != nil {
		return 0, err
	}
	return int64(stat.Bavail) * int64(stat.Bsize), nil
}
