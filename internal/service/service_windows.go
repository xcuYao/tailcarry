//go:build windows

package service

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func startupScriptPath() (string, error) {
	appData := os.Getenv("APPDATA")
	if appData == "" {
		return "", fmt.Errorf("APPDATA environment variable is not set")
	}
	return filepath.Join(appData, "Microsoft", "Windows", "Start Menu", "Programs", "Startup", "tailcarry.vbs"), nil
}

// Install places a silent VBScript launcher into the user's Startup folder.
func Install(opts Options) error {
	p, err := startupScriptPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	var cmdParts []string
	cmdParts = append(cmdParts, `"""`+opts.Binary+`"""`)
	for _, a := range opts.Args {
		cmdParts = append(cmdParts, `"""`+a+`"""`)
	}
	vbs := fmt.Sprintf("Set WshShell = CreateObject(\"WScript.Shell\")\r\nWshShell.Run %s, 0, False\r\n",
		strings.Join(cmdParts, " & \" \" & "))
	if err := os.WriteFile(p, []byte(vbs), 0o644); err != nil {
		return err
	}
	fmt.Printf("installed Windows startup launcher: %s\n", p)
	return nil
}

// Uninstall removes the Startup folder launcher.
func Uninstall(_ bool) error {
	p, err := startupScriptPath()
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	fmt.Printf("removed Windows startup launcher: %s\n", p)
	return nil
}
