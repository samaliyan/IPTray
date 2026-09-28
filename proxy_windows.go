//go:build windows

package main

import (
	"golang.org/x/sys/windows/registry"
)

func readProxySettings() ProxySettings {
	var ps ProxySettings
	k, err := registry.OpenKey(registry.CURRENT_USER,
		`Software\Microsoft\Windows\CurrentVersion\Internet Settings`, registry.QUERY_VALUE)
	if err != nil {
		return ps
	}
	defer k.Close()
	if v, _, err := k.GetIntegerValue("ProxyEnable"); err == nil && v != 0 {
		ps.Enabled = true
	}
	ps.Server, _, _ = k.GetStringValue("ProxyServer")
	ps.PACURL, _, _ = k.GetStringValue("AutoConfigURL")

	// "Automatically detect settings" lives in a binary blob; bit 0x08 of byte 8.
	if c, err := registry.OpenKey(registry.CURRENT_USER,
		`Software\Microsoft\Windows\CurrentVersion\Internet Settings\Connections`, registry.QUERY_VALUE); err == nil {
		if b, _, err := c.GetBinaryValue("DefaultConnectionSettings"); err == nil && len(b) > 8 {
			ps.AutoDetect = b[8]&0x08 != 0
		}
		c.Close()
	}
	return ps
}
