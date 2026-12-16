//go:build !windows

package ssh

import (
	"fmt"
	"io"
	"net"
	"os"
)

func dialAgentConn() (io.ReadWriteCloser, error) {
	sock := os.Getenv("SSH_AUTH_SOCK")
	if sock == "" {
		return nil, fmt.Errorf("SSH_AUTH_SOCK not set")
	}
	return net.Dial("unix", sock)
}
