//go:build windows

package history

import "golang.org/x/sys/windows"

// fsSpace returns the size of the volume holding dir and the bytes
// available on it to the calling user (quotas applied).
func fsSpace(dir string) (total, free uint64, err error) {
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0, 0, err
	}
	var avail, tot, totFree uint64
	if err := windows.GetDiskFreeSpaceEx(p, &avail, &tot, &totFree); err != nil {
		return 0, 0, err
	}
	return tot, avail, nil
}
