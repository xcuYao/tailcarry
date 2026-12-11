//go:build darwin

package main

import (
	"fmt"
	"os/exec"
	"strings"
)

// launchSSHTerminal opens macOS Terminal.app and runs `tailscale ssh <target>`.
func launchSSHTerminal(tailscaleCLI, target string) error {
	cmdStr := fmt.Sprintf("'%s' ssh '%s'", escapeSingleQuotes(tailscaleCLI), escapeSingleQuotes(target))
	script := fmt.Sprintf(`tell application "Terminal"
	activate
	do script %q
end tell`, cmdStr)
	return exec.Command("osascript", "-e", script).Start()
}

func escapeSingleQuotes(s string) string {
	return strings.ReplaceAll(s, "'", `'\''`)
}
