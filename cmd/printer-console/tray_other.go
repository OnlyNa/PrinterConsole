//go:build !windows

package main

import "context"

func traySupported() bool {
	return false
}

func runTray(ctx context.Context, cfg trayConfig) error {
	<-ctx.Done()
	return nil
}

func showErrorDialog(title, message string) {}
