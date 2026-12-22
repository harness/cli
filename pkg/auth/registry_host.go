// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"fmt"
	"net"
	"net/url"
	"strings"
)

// RegistryHost returns the case-insensitive host[:port] key used by Docker
// credential configuration. Schemes and URL paths do not identify a registry.
func RegistryHost(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("registry host is empty")
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("invalid registry host URL")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("registry host URL must use http or https")
	}
	hostname := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if hostname == "" {
		return "", fmt.Errorf("registry host is empty")
	}
	port := u.Port()
	if strings.Contains(hostname, ":") {
		if port == "" {
			return "[" + hostname + "]", nil
		}
		return net.JoinHostPort(hostname, port), nil
	}
	if port != "" {
		return hostname + ":" + port, nil
	}
	return hostname, nil
}
