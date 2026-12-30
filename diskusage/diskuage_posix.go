//go:build !windows

package diskusage

import (
	"os"
	"syscall"
)

// DiskUsage shows disk usage of path/disk
func DiskUsage(path string) (*DiskStatus, error) {
	fs := syscall.Statfs_t{}
	err := syscall.Statfs(path, &fs)
	if err != nil {
		return nil, err
	}
	status := &DiskStatus{
		All:  int64(fs.Blocks) * int64(fs.Bsize),
		Used: int64(fs.Blocks-fs.Bfree) * int64(fs.Bsize),
		Free: int64(fs.Bavail) * int64(fs.Bsize),
	}
	if os.Geteuid() == 0 { // as on LibreELEC: root can also use what is kept for it, 5% of an ext4 disk
		status.Free = int64(fs.Bfree) * int64(fs.Bsize)
	}
	return status, nil
}
