//go:build darwin

package service

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const plistLabel = "dev.tailcarry.agent"

func plistPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Library", "LaunchAgents", plistLabel+".plist"), nil
}

// Install writes a macOS LaunchAgent plist and loads it via launchctl.
func Install(opts Options) error {
	p, err := plistPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	home, _ := os.UserHomeDir()
	logPath := filepath.Join(home, "Library", "Logs", "tailcarry.log")

	var argsXML strings.Builder
	fmt.Fprintf(&argsXML, "\t\t<string>%s</string>\n", xmlEscape(opts.Binary))
	for _, a := range opts.Args {
		fmt.Fprintf(&argsXML, "\t\t<string>%s</string>\n", xmlEscape(a))
	}

	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>%s</string>
	<key>ProgramArguments</key>
	<array>
%s	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<true/>
	<key>StandardOutPath</key>
	<string>%s</string>
	<key>StandardErrorPath</key>
	<string>%s</string>
</dict>
</plist>
`, plistLabel, argsXML.String(), xmlEscape(logPath), xmlEscape(logPath))

	if err := os.WriteFile(p, []byte(plist), 0o644); err != nil {
		return err
	}
	_ = exec.Command("launchctl", "unload", p).Run()
	if out, err := exec.Command("launchctl", "load", "-w", p).CombinedOutput(); err != nil {
		return fmt.Errorf("launchctl load %s: %v: %s", p, err, strings.TrimSpace(string(out)))
	}
	fmt.Printf("installed LaunchAgent: %s\nlogs: %s\n", p, logPath)
	return nil
}

// Uninstall unloads and removes the macOS LaunchAgent plist.
func Uninstall(_ bool) error {
	p, err := plistPath()
	if err != nil {
		return err
	}
	_ = exec.Command("launchctl", "unload", "-w", p).Run()
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	fmt.Printf("removed LaunchAgent: %s\n", p)
	return nil
}

func xmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
	return r.Replace(s)
}
