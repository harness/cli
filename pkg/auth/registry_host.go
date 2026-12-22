// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
)

// RegistryAuthority is the scheme, normalized hostname, and effective port of a registry.
type RegistryAuthority struct {
	scheme         string
	schemeExplicit bool
	hostname       string
	port           string
	portExplicit   bool
}

// ParseRegistryAuthority parses a registry host or HTTP(S) URL. URL paths do not
// identify a registry; credentials remain confined to scheme, host, and port.
func ParseRegistryAuthority(raw string) (RegistryAuthority, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return RegistryAuthority{}, errors.New("server address is empty")
	}
	if strings.ContainsAny(raw, "\r\n") {
		return RegistryAuthority{}, errors.New("server address must contain exactly one host")
	}
	schemeExplicit := strings.Contains(raw, "://")
	if !schemeExplicit {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return RegistryAuthority{}, err
	}
	u.Scheme = strings.ToLower(u.Scheme)
	if u.Scheme != "https" && u.Scheme != "http" {
		return RegistryAuthority{}, fmt.Errorf("unsupported URL scheme %q", u.Scheme)
	}
	if u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return RegistryAuthority{}, errors.New("expected a registry host without user information, query, or fragment")
	}
	hostname := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if hostname == "" {
		return RegistryAuthority{}, errors.New("host is empty")
	}
	port := u.Port()
	portExplicit := port != ""
	if portExplicit {
		portNumber, err := strconv.ParseUint(port, 10, 16)
		if err != nil || portNumber == 0 {
			return RegistryAuthority{}, errors.New("port must be an integer between 1 and 65535")
		}
		port = strconv.FormatUint(portNumber, 10)
	} else if strings.HasSuffix(u.Host, ":") {
		return RegistryAuthority{}, errors.New("port must be an integer between 1 and 65535")
	} else if u.Scheme == "https" {
		port = "443"
	} else {
		port = "80"
	}
	return RegistryAuthority{
		scheme:         u.Scheme,
		schemeExplicit: schemeExplicit,
		hostname:       hostname,
		port:           port,
		portExplicit:   portExplicit,
	}, nil
}

// Matches reports whether two authorities identify the same registry. A bare
// host has no scheme to confine; its inferred HTTPS port still must match.
func (a RegistryAuthority) Matches(other RegistryAuthority) bool {
	return a.hostname == other.hostname && a.port == other.port && (!a.schemeExplicit || a.scheme == other.scheme)
}

// Host returns Docker's normalized host[:port] credential-configuration key.
func (a RegistryAuthority) Host() string {
	host := a.hostname
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	defaultPort := (a.scheme == "https" && a.port == "443") || (a.scheme == "http" && a.port == "80")
	if a.portExplicit || !defaultPort {
		return net.JoinHostPort(a.hostname, a.port)
	}
	return host
}

// URL returns the normalized scheme and authority without a path.
func (a RegistryAuthority) URL() string {
	return a.scheme + "://" + a.Host()
}

// RegistryHost returns the case-insensitive host[:port] key used by Docker
// credential configuration. Schemes and URL paths do not identify a registry.
func RegistryHost(raw string) (string, error) {
	authority, err := ParseRegistryAuthority(raw)
	if err != nil {
		return "", err
	}
	return authority.Host(), nil
}
