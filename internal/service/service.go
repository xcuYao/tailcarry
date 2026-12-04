package service

// Options configures the installed background service.
type Options struct {
	Binary string
	Args   []string
	System bool // Linux only: install system-wide systemd unit instead of user unit
}
