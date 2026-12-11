//go:build darwin

package main

import (
	"fmt"
	"os/exec"
	"strings"
)

// launchSSHTerminal opens macOS Terminal.app and runs the system `ssh` client.
// Using regular `ssh` works with both Tailscale SSH servers and standard
// OpenSSH, and avoids the macOS App Store Tailscale.app sandbox restriction.
func launchSSHTerminal(target string) error {
	cmdStr := fmt.Sprintf("ssh '%s'", escapeSingleQuotes(target))
	script := fmt.Sprintf(`tell application "Terminal"
	activate
	do script %q
end tell`, cmdStr)
	return exec.Command("osascript", "-e", script).Start()
}

func escapeSingleQuotes(s string) string {
	return strings.ReplaceAll(s, "'", `'\''`)
}
