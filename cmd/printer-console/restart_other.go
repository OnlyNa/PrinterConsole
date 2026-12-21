//go:build !windows

package main

import (
	"os"
	"os/exec"
)

func startUpdatedProcess(exe string, args []string) error {
	cmd := exec.Command(exe, args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Start()
}
