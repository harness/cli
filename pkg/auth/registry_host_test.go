// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package auth

import "testing"

func TestRegistryHost(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		want    string
		wantErr bool
	}{
		{name: "bare host", raw: "registry.example.test", want: "registry.example.test"},
		{name: "scheme slash and case", raw: " HTTPS://REGISTRY.EXAMPLE.TEST/ ", want: "registry.example.test"},
		{name: "path is not host identity", raw: "https://registry.example.test/v2/", want: "registry.example.test"},
		{name: "port", raw: "registry.example.test:5443", want: "registry.example.test:5443"},
		{name: "explicit default port", raw: "https://registry.example.test:443", want: "registry.example.test:443"},
		{name: "trailing dot", raw: "registry.example.test.", want: "registry.example.test"},
		{name: "bare IPv6", raw: "[2001:DB8::1]", want: "[2001:db8::1]"},
		{name: "bracketed IPv6 with scheme", raw: "https://[2001:DB8::1]/", want: "[2001:db8::1]"},
		{name: "IPv6 with port", raw: "https://[2001:DB8::1]:5443/", want: "[2001:db8::1]:5443"},
		{name: "bare IPv6 with port", raw: "[2001:DB8::1]:5443", want: "[2001:db8::1]:5443"},
		{name: "empty", raw: " ", wantErr: true},
		{name: "missing host", raw: "https:///path", wantErr: true},
		{name: "unsupported scheme", raw: "ftp://registry.example.test", wantErr: true},
		{name: "userinfo", raw: "https://user@registry.example.test", wantErr: true},
		{name: "query", raw: "https://registry.example.test/?x=1", wantErr: true},
		{name: "fragment", raw: "https://registry.example.test/#fragment", wantErr: true},
		{name: "bad port", raw: "registry.example.test:bad", wantErr: true},
		{name: "multiple hosts", raw: "registry.example.test\nother.example.test", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := RegistryHost(tt.raw)
			if (err != nil) != tt.wantErr {
				t.Fatalf("RegistryHost() error = %v, wantErr %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("RegistryHost() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRegistryAuthorityMatchesSchemeAndEffectivePort(t *testing.T) {
	tests := []struct {
		name    string
		saved   string
		request string
		want    bool
	}{
		{name: "bare HTTPS host", saved: "https://registry.example.test", request: "registry.example.test", want: true},
		{name: "explicit default port", saved: "https://registry.example.test", request: "https://registry.example.test:443", want: true},
		{name: "case path and trailing dot", saved: "https://registry.example.test", request: "HTTPS://REGISTRY.EXAMPLE.TEST.:443/v2/", want: true},
		{name: "HTTP explicit default port", saved: "http://registry.example.test", request: "http://registry.example.test:80", want: true},
		{name: "HTTP downgrade", saved: "https://registry.example.test", request: "http://registry.example.test:443", want: false},
		{name: "HTTPS upgrade", saved: "http://registry.example.test:8080", request: "https://registry.example.test:8080", want: false},
		{name: "wrong effective port", saved: "https://registry.example.test", request: "registry.example.test:8443", want: false},
		{name: "lookalike host", saved: "https://registry.example.test", request: "registry.example.test.attacker.invalid", want: false},
		{name: "IPv6", saved: "https://[2001:db8::1]", request: "https://[2001:DB8::1]/v2/", want: true},
		{name: "IPv6 wrong port", saved: "https://[2001:db8::1]", request: "https://[2001:db8::1]:5443", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			saved, err := ParseRegistryAuthority(tt.saved)
			if err != nil {
				t.Fatal(err)
			}
			request, err := ParseRegistryAuthority(tt.request)
			if err != nil {
				t.Fatal(err)
			}
			if got := request.Matches(saved); got != tt.want {
				t.Errorf("Matches() = %t, want %t", got, tt.want)
			}
		})
	}
}
