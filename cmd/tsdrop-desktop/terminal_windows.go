//go:build windows

package main

import (
	"fmt"
	"os/exec"
)

// launchSSHTerminal opens Windows Terminal (if installed) or PowerShell to run
// `tailscale ssh <target>`.
func launchSSHTerminal(tailscaleCLI, target string) error {
	if wt, err := exec.LookPath("wt.exe"); err == nil {
		return exec.Command(wt, "new-tab", "--title", "SSH "+target, tailscaleCLI, "ssh", target).Start()
	}
	psCmd := fmt.Sprintf("& '%s' ssh '%s'", tailscaleCLI, target)
	return exec.Command("cmd", "/c", "start", "powershell", "-NoExit", "-Command", psCmd).Start()
}
