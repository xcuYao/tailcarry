//go:build !darwin && !windows

package main

import "fmt"

func launchSSHTerminal(_ string) error {
	return fmt.Errorf("launching SSH terminal is not supported on this OS")
}
