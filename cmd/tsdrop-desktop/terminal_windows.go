//go:build windows

package main

import (
	"fmt"
	"os/exec"
)

// launchSSHTerminal opens Windows Terminal (if installed) or PowerShell to run
// the system `ssh` client directly to the peer's Tailscale IP.
func launchSSHTerminal(target string) error {
	if wt, err := exec.LookPath("wt.exe"); err == nil {
		return exec.Command(wt, "new-tab", "--title", "SSH "+target, "ssh", target).Start()
	}
	psCmd := fmt.Sprintf("ssh '%s'", target)
	return exec.Command("cmd", "/c", "start", "powershell", "-NoExit", "-Command", psCmd).Start()
}
