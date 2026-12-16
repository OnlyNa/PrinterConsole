//go:build windows

package ssh

import (
	"io"
	"os"

	"golang.org/x/sys/windows"
)

func dialWindowsOpenSSHAgent() (io.ReadWriteCloser, error) {
	pipePath, err := windows.UTF16PtrFromString(`\\.\pipe\openssh-ssh-agent`)
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(
		pipePath,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		0,
		nil,
		windows.OPEN_EXISTING,
		0,
		0,
	)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(handle), "openssh-ssh-agent"), nil
}

func dialAgentConn() (io.ReadWriteCloser, error) {
	return dialWindowsOpenSSHAgent()
}
