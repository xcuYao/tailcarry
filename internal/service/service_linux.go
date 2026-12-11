//go:build linux

package service

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func unitPath(system bool) (string, error) {
	if system {
		return "/etc/systemd/system/tailcarry.service", nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "systemd", "user", "tailcarry.service"), nil
}

// Install writes a systemd unit (user by default, or system with --system)
// and enables + starts it.
func Install(opts Options) error {
	p, err := unitPath(opts.System)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	parts := append([]string{opts.Binary}, opts.Args...)
	for i, s := range parts {
		if strings.ContainsAny(s, " \t\"") {
			parts[i] = fmt.Sprintf("%q", s)
		}
	}
	wantedBy := "default.target"
	if opts.System {
		wantedBy = "multi-user.target"
	}
	unit := fmt.Sprintf(`[Unit]
Description=TailCarry Tailscale file and message transfer service
After=network-online.target tailscaled.service

[Service]
ExecStart=%s
Restart=always
RestartSec=5

[Install]
WantedBy=%s
`, strings.Join(parts, " "), wantedBy)

	if err := os.WriteFile(p, []byte(unit), 0o644); err != nil {
		return err
	}

	scArgs := func(a ...string) []string {
		if opts.System {
			return a
		}
		return append([]string{"--user"}, a...)
	}
	if out, err := exec.Command("systemctl", scArgs("daemon-reload")...).CombinedOutput(); err != nil {
		return fmt.Errorf("systemctl daemon-reload: %v: %s", err, strings.TrimSpace(string(out)))
	}
	if out, err := exec.Command("systemctl", scArgs("enable", "--now", "tailcarry.service")...).CombinedOutput(); err != nil {
		return fmt.Errorf("systemctl enable --now: %v: %s", err, strings.TrimSpace(string(out)))
	}
	fmt.Printf("installed systemd unit: %s\n", p)
	if !opts.System {
		fmt.Println("tip: run `sudo loginctl enable-linger $USER` so tailcarry keeps running after logout.")
	}
	return nil
}

// Uninstall disables and removes the systemd unit.
func Uninstall(system bool) error {
	p, err := unitPath(system)
	if err != nil {
		return err
	}
	scArgs := func(a ...string) []string {
		if system {
			return a
		}
		return append([]string{"--user"}, a...)
	}
	_ = exec.Command("systemctl", scArgs("disable", "--now", "tailcarry.service")...).Run()
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	_ = exec.Command("systemctl", scArgs("daemon-reload")...).Run()
	fmt.Printf("removed systemd unit: %s\n", p)
	return nil
}
