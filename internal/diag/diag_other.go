//go:build !windows

package diag

import (
	"os"
	"strings"
)

type osProxyReader struct{}

func (osProxyReader) ReadSystemProxy() SystemProxy {
	sp := SystemProxy{Source: "env"}
	for _, key := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			sp.Enabled = true
			sp.Server = v
			break
		}
	}
	if np := strings.TrimSpace(os.Getenv("NO_PROXY")); np != "" {
		sp.Override = strings.ReplaceAll(np, ",", ";")
	} else if np := strings.TrimSpace(os.Getenv("no_proxy")); np != "" {
		sp.Override = strings.ReplaceAll(np, ",", ";")
	}
	return sp
}
