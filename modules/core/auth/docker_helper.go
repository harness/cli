// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/cmdctx"
)

const (
	dockerCredentialUsername  = "_harness_sso_token"
	dockerCredentialsNotFound = "credentials not found in native keychain"
)

type dockerCredential struct {
	ServerURL string `json:"ServerURL"`
	Username  string `json:"Username"`
	Secret    string `json:"Secret"`
}

func DockerHelperHandler(ctx *cmdctx.Ctx) error {
	return runDockerHelper(ctx, os.Stdin, os.Stdout)
}

func runDockerHelper(ctx *cmdctx.Ctx, in io.Reader, out io.Writer) error {
	switch ctx.Id {
	case "store":
		_, err := io.Copy(io.Discard, in)
		return err
	case "erase":
		return nil
	case "get", "list":
	default:
		return fmt.Errorf("unsupported docker credential helper operation %q — expected get, store, erase, or list", ctx.Id)
	}

	if ctx.Id == "get" {
		input, err := io.ReadAll(in)
		if err != nil {
			return fmt.Errorf("reading registry host: %w", err)
		}
		serverURL := strings.TrimSpace(string(input))
		if serverURL == "" {
			return fmt.Errorf("registry host is required on stdin")
		}
		requestedHost, err := auth.RegistryHost(serverURL)
		if err != nil {
			return fmt.Errorf("%s", dockerCredentialsNotFound)
		}
		resolved, registryHost, err := dockerHelperProfile(ctx)
		if err != nil || requestedHost != registryHost {
			return fmt.Errorf("%s", dockerCredentialsNotFound)
		}
		if err := auth.CheckAndUpdateAccessToken(resolved, time.Now()); err != nil {
			return fmt.Errorf("could not refresh the SSO token — run '%s' to log in again", dockerHelperLoginHint(resolved))
		}
		return json.NewEncoder(out).Encode(dockerCredential{
			ServerURL: serverURL,
			Username:  dockerCredentialUsername,
			Secret:    resolved.SSOToken,
		})
	}

	_, registryHost, err := dockerHelperProfile(ctx)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(map[string]string{registryHost: dockerCredentialUsername})
}

func dockerHelperProfile(ctx *cmdctx.Ctx) (*auth.ResolvedAuth, string, error) {
	resolved, err := auth.Load(cmdctx.GetString(ctx.FlagValues, "profile"))
	if err != nil {
		return nil, "", err
	}
	if resolved.AuthType != auth.AuthTypeSSO || !strings.HasPrefix(resolved.Source, "profile:") {
		return nil, "", fmt.Errorf("docker credentials require a saved SSO profile — run '%s' to log in", dockerHelperLoginHint(resolved))
	}
	if resolved.RegistryURLImplicit {
		return nil, "", fmt.Errorf("the active SSO profile is missing registry_url — run '%s' to log in again", dockerHelperLoginHint(resolved))
	}
	registryHost, err := auth.RegistryHost(resolved.RegistryURL)
	if err != nil {
		return nil, "", fmt.Errorf("the active SSO profile has an invalid registry_url — run '%s' to log in again", dockerHelperLoginHint(resolved))
	}
	return resolved, registryHost, nil
}

func dockerHelperLoginHint(resolved *auth.ResolvedAuth) string {
	if profileName, ok := strings.CutPrefix(resolved.Source, "profile:"); ok {
		return "harness --profile " + profileName + " auth login --sso --overwrite"
	}
	return "harness auth login --sso"
}
