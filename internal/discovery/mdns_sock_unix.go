//go:build !windows

package discovery

import "syscall"

const mdnsListenAddrIPv4 = "0.0.0.0:5353"

func mdnsSocketControl(network, address string, c syscall.RawConn) error {
	var sockErr error
	if err := c.Control(func(fd uintptr) {
		sockErr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1)
		_ = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, 0x0f /* SO_REUSEPORT */, 1)
	}); err != nil {
		return err
	}
	return sockErr
}
