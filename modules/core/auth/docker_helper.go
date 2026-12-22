// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strings"
	"time"

	coreauth "github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/cmdctx"
)

const (
	dockerHelperUsername  = "_harness_sso_token"
	dockerHelperNotFound  = "credentials not found in native keychain"
	dockerHelperOperation = "get, store, erase, or list"
)

type dockerCredential struct {
	Username string
	Secret   string
}

type dockerRegistryAuthority struct {
	scheme         string
	schemeExplicit bool
	hostname       string
	port           string
}

func DockerHelperHandler(ctx *cmdctx.Ctx) error {
	operation := ctx.Id
	switch operation {
	case "store", "erase":
		return nil
	case "get", "list":
	case "":
		return fmt.Errorf("docker credential helper operation is required: expected %s", dockerHelperOperation)
	default:
		return fmt.Errorf("unsupported docker credential helper operation %q: expected %s", operation, dockerHelperOperation)
	}

	profileFlag := cmdctx.GetString(ctx.FlagValues, "profile")
	resolved, err := loadDockerHelperProfile(profileFlag)
	if err != nil {
		return err
	}
	profileName := dockerHelperProfileName(resolved)
	if !resolved.HasSavedRegistryURL {
		return fmt.Errorf("profile %q has no saved registry_url; run '%s' to reauthenticate and retry registry discovery", profileName, dockerHelperLoginCommand(profileName))
	}
	registry, err := parseDockerRegistryAuthority(resolved.RegistryURL)
	if err != nil {
		return fmt.Errorf("profile %q has invalid registry_url %q: %w; run '%s' to reauthenticate", profileName, resolved.RegistryURL, err, dockerHelperLoginCommand(profileName))
	}

	if operation == "list" {
		return json.NewEncoder(os.Stdout).Encode(map[string]string{registry.url(): dockerHelperUsername})
	}

	input, err := readDockerHelperHost()
	if err != nil {
		return err
	}
	requested, err := parseDockerRegistryAuthority(input)
	if err != nil {
		return fmt.Errorf("invalid Docker registry server address: %w", err)
	}
	if !requested.matches(registry) {
		return errors.New(dockerHelperNotFound)
	}
	if err := coreauth.CheckAndUpdateAccessToken(resolved, time.Now()); err != nil {
		return fmt.Errorf("refreshing SSO credentials: %w; run '%s' to log in again", err, dockerHelperLoginCommand(dockerHelperProfileName(resolved)))
	}

	return json.NewEncoder(os.Stdout).Encode(dockerCredential{
		Username: dockerHelperUsername,
		Secret:   resolved.SSOToken,
	})
}

func readDockerHelperHost() (string, error) {
	input, err := io.ReadAll(os.Stdin)
	if err != nil {
		return "", fmt.Errorf("reading Docker registry server address from stdin: %w", err)
	}
	return strings.TrimSpace(string(input)), nil
}

func loadDockerHelperProfile(profileFlag string) (*coreauth.ResolvedAuth, error) {
	profileName := coreauth.EffectiveProfileSelector(profileFlag)
	if profileName == "" || coreauth.IsReservedProfileName(profileName) {
		profileName = "default"
	}
	resolved, err := coreauth.Load(profileFlag)
	if err != nil {
		return nil, fmt.Errorf("%w; run '%s' to authenticate an SSO profile", err, dockerHelperLoginCommand(profileName))
	}
	if !strings.HasPrefix(resolved.Source, "profile:") {
		return nil, fmt.Errorf("docker credential helper requires a saved SSO profile; environment and pipeline auth are not supported — run '%s'", dockerHelperLoginCommand(profileName))
	}
	if resolved.AuthType != coreauth.AuthTypeSSO {
		return nil, fmt.Errorf("profile %q does not use SSO; docker credential helper supports SSO only — run '%s'", dockerHelperProfileName(resolved), dockerHelperLoginCommand(dockerHelperProfileName(resolved)))
	}
	return resolved, nil
}

func dockerHelperProfileName(resolved *coreauth.ResolvedAuth) string {
	return strings.TrimPrefix(resolved.Source, "profile:")
}

func dockerHelperLoginCommand(profileName string) string {
	if profileName == "" || coreauth.IsReservedProfileName(profileName) {
		profileName = "default"
	}
	return fmt.Sprintf("harness auth login --profile %s --sso", profileName)
}

func parseDockerRegistryAuthority(raw string) (dockerRegistryAuthority, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return dockerRegistryAuthority{}, errors.New("server address is empty")
	}
	if strings.ContainsAny(raw, "\r\n") {
		return dockerRegistryAuthority{}, errors.New("server address must contain exactly one host")
	}
	schemeExplicit := strings.Contains(raw, "://")
	if !schemeExplicit {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return dockerRegistryAuthority{}, err
	}
	u.Scheme = strings.ToLower(u.Scheme)
	if u.Scheme != "https" && u.Scheme != "http" {
		return dockerRegistryAuthority{}, fmt.Errorf("unsupported URL scheme %q", u.Scheme)
	}
	if u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return dockerRegistryAuthority{}, errors.New("expected only a scheme, host, and optional port")
	}
	hostname := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if hostname == "" {
		return dockerRegistryAuthority{}, errors.New("host is empty")
	}
	port := u.Port()
	if port == "" {
		if u.Scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	return dockerRegistryAuthority{scheme: u.Scheme, schemeExplicit: schemeExplicit, hostname: hostname, port: port}, nil
}

func (a dockerRegistryAuthority) matches(other dockerRegistryAuthority) bool {
	return a.hostname == other.hostname && a.port == other.port && (!a.schemeExplicit || a.scheme == other.scheme)
}

func (a dockerRegistryAuthority) url() string {
	host := a.hostname
	if (a.scheme == "https" && a.port != "443") || (a.scheme == "http" && a.port != "80") || strings.Contains(host, ":") {
		host = net.JoinHostPort(host, a.port)
	}
	return a.scheme + "://" + host
}
