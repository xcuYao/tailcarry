package config

import (
	"path/filepath"
	"testing"
)

func TestLoadSaveConfig(t *testing.T) {
	p := filepath.Join(t.TempDir(), "tailcarry", "config.json")
	cfg, err := LoadFrom(p)
	if err != nil || cfg.Inbox != "" {
		t.Fatalf("missing file load = (%+v, %v)", cfg, err)
	}
	want := Config{Inbox: "/tmp/my-inbox", SSHUsers: map[string]string{"my-nas": "admin"}}
	if err := SaveTo(p, want); err != nil {
		t.Fatal(err)
	}
	got, err := LoadFrom(p)
	if err != nil || got.Inbox != want.Inbox || got.SSHUsers["my-nas"] != "admin" {
		t.Fatalf("roundtrip = (%+v, %v), want %+v", got, err, want)
	}
}
