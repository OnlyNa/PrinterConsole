//go:build windows

package main

import (
	"os/exec"
)

func startUpdatedProcess(exe string, args []string) error {
	cmd := exec.Command(exe, args...)
	return cmd.Start()
}
