// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

var errDockerHelperNotFound = errors.New(dockerHelperNotFound)

type dockerCredential struct {
	ServerURL string
	Username  string
	Secret    string
}

func DockerHelperHandler(ctx *cmdctx.Ctx) error {
	err := serveDockerHelper(ctx)
	if errors.Is(err, errDockerHelperNotFound) {
		// Docker reads this message from stdout; the empty error keeps stderr silent.
		fmt.Println(dockerHelperNotFound)
		return errors.New("")
	}
	return err
}

func serveDockerHelper(ctx *cmdctx.Ctx) error {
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

	if operation == "list" {
		_, registry, err := loadDockerHelperProfile(cmdctx.GetString(ctx.FlagValues, "profile"))
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]string{registry.Host(): dockerHelperUsername})
	}

	input, err := readDockerHelperHost()
	if err != nil {
		return err
	}
	if input == "" {
		return errors.New("registry host is required on stdin")
	}
	requested, err := coreauth.ParseRegistryAuthority(input)
	if err != nil {
		return errDockerHelperNotFound
	}
	resolved, registry, err := loadDockerHelperProfile(cmdctx.GetString(ctx.FlagValues, "profile"))
	if err != nil {
		return err
	}
	if !requested.Matches(registry) {
		return errDockerHelperNotFound
	}
	if err := coreauth.CheckAndUpdateAccessToken(resolved, time.Now()); err != nil {
		if errors.Is(err, coreauth.ErrCredentialsLockBusy) {
			return err
		}
		return fmt.Errorf("could not refresh the SSO token — run '%s' to log in again", dockerHelperLoginCommand(dockerHelperProfileName(resolved)))
	}

	return json.NewEncoder(os.Stdout).Encode(dockerCredential{
		ServerURL: input,
		Username:  dockerHelperUsername,
		Secret:    resolved.SSOToken,
	})
}

func readDockerHelperHost() (string, error) {
	input, err := io.ReadAll(os.Stdin)
	if err != nil {
		return "", fmt.Errorf("reading Docker registry server address from stdin: %w", err)
	}
	return strings.TrimSpace(string(input)), nil
}

func loadDockerHelperProfile(profileFlag string) (*coreauth.ResolvedAuth, coreauth.RegistryAuthority, error) {
	resolved, err := coreauth.Load(profileFlag)
	if err != nil || !strings.HasPrefix(resolved.Source, "profile:") || resolved.AuthType != coreauth.AuthTypeSSO {
		return nil, coreauth.RegistryAuthority{}, errDockerHelperNotFound
	}
	if !resolved.HasSavedRegistryURL {
		profileName := dockerHelperProfileName(resolved)
		return nil, coreauth.RegistryAuthority{}, fmt.Errorf("profile %q has no saved registry_url; run '%s' to save an explicit registry URL", profileName, dockerHelperLoginCommand(profileName))
	}
	registry, err := coreauth.ParseRegistryAuthority(resolved.RegistryURL)
	if err != nil {
		return nil, coreauth.RegistryAuthority{}, errDockerHelperNotFound
	}
	return resolved, registry, nil
}

func dockerHelperProfileName(resolved *coreauth.ResolvedAuth) string {
	return strings.TrimPrefix(resolved.Source, "profile:")
}

func dockerHelperLoginCommand(profileName string) string {
	if profileName == "" || coreauth.IsReservedProfileName(profileName) {
		profileName = "default"
	}
	return fmt.Sprintf("harness --profile %s auth login --sso --overwrite", profileName)
}
