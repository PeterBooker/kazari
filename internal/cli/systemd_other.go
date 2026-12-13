//go:build !linux

package cli

func HostSystemd() *Systemd { return nil }
