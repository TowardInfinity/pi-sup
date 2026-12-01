//go:build windows

package daemon

import (
	"os"
	"syscall"
)

// errorSharingViolation is ERROR_SHARING_VIOLATION, which package syscall does not export.
const errorSharingViolation syscall.Errno = 32

// lockFile opens path with no sharing, so a second daemon cannot open it while the first is
// alive. Windows closes the handle, and so drops the lock, when the process dies.
func lockFile(path string) (*os.File, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := syscall.CreateFile(p, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, nil,
		syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		if err == errorSharingViolation {
			return nil, ErrAlreadyRunning
		}
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}
