//go:build windows

package discovery

import (
	"syscall"

	"golang.org/x/sys/windows"
)

const mdnsListenAddrIPv4 = "224.0.0.0:5353"

func mdnsSocketControl(network, address string, c syscall.RawConn) error {
	var sockErr error
	if err := c.Control(func(fd uintptr) {
		sockErr = windows.SetsockoptInt(windows.Handle(fd), windows.SOL_SOCKET, windows.SO_REUSEADDR, 1)
	}); err != nil {
		return err
	}
	return sockErr
}
