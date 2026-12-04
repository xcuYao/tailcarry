//go:build !windows

package tsclient

import "os/exec"

func hideWindow(*exec.Cmd) {}
