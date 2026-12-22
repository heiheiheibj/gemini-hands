//go:build windows

package diag

import (
	"strings"

	"golang.org/x/sys/windows/registry"
)

type osProxyReader struct{}

func (osProxyReader) ReadSystemProxy() SystemProxy {
	sp := SystemProxy{Source: "windows-registry"}
	k, err := registry.OpenKey(
		registry.CURRENT_USER,
		`Software\Microsoft\Windows\CurrentVersion\Internet Settings`,
		registry.QUERY_VALUE,
	)
	if err != nil {
		sp.Err = err.Error()
		return sp
	}
	defer k.Close()

	if val, _, err := k.GetIntegerValue("ProxyEnable"); err == nil && val != 0 {
		sp.Enabled = true
	}
	if val, _, err := k.GetStringValue("ProxyServer"); err == nil {
		sp.Server = strings.TrimSpace(val)
	}
	if val, _, err := k.GetStringValue("ProxyOverride"); err == nil {
		sp.Override = strings.TrimSpace(val)
	}
	if val, _, err := k.GetStringValue("AutoConfigURL"); err == nil {
		sp.AutoConfigURL = strings.TrimSpace(val)
	}
	return sp
}
