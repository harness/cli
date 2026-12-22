// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package har

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/cmdctx"
)

const configureRegistryDockerHandlerID = "configure_registry_docker"

func configureDocker(ctx *cmdctx.Ctx) error {
	a := ctx.Auth
	if a == nil {
		var err error
		a, err = auth.Load(cmdctx.GetString(ctx.FlagValues, "profile"))
		if err != nil {
			return err
		}
		ctx.Auth = a
	}
	if a.AuthType != auth.AuthTypeSSO || !strings.HasPrefix(a.Source, "profile:") {
		return fmt.Errorf("configure registry:docker requires a saved SSO profile — run 'harness auth login --sso'")
	}
	if a.RegistryURLImplicit {
		return fmt.Errorf("the active SSO profile is missing registry_url — run '%s' to log in again", a.LoginHint("login --sso"))
	}
	if err := resolvePackageHost(ctx); err != nil {
		return err
	}
	registryHost, err := auth.RegistryHost(a.RegistryURL)
	if err != nil {
		return fmt.Errorf("the active SSO profile has an invalid registry_url")
	}
	configPath, err := dockerConfigPath()
	if err != nil {
		return err
	}
	changed, backupPath, err := updateDockerCredHelper(configPath, registryHost)
	if err != nil {
		return err
	}
	if backupPath != "" {
		fmt.Printf("Backed up existing Docker config → %s\n", backupPath)
	}
	if !changed {
		fmt.Printf("Docker credential helper is already configured for %s (%s)\n", registryHost, configPath)
		return nil
	}
	fmt.Printf("Configured Docker credential helper for %s (%s)\n", registryHost, configPath)
	return nil
}

func dockerConfigPath() (string, error) {
	if dir := os.Getenv("DOCKER_CONFIG"); dir != "" {
		return filepath.Join(dir, "config.json"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("getting home directory: %w", err)
	}
	return filepath.Join(home, ".docker", "config.json"), nil
}

func updateDockerCredHelper(configPath, registryHost string) (bool, string, error) {
	config := map[string]json.RawMessage{}
	data, err := os.ReadFile(configPath)
	exists := true
	if errors.Is(err, os.ErrNotExist) {
		exists = false
	} else if err != nil {
		return false, "", fmt.Errorf("reading Docker config: %w", err)
	} else {
		if err := json.Unmarshal(data, &config); err != nil || config == nil {
			return false, "", fmt.Errorf("parsing Docker config %s: expected a valid JSON object", configPath)
		}
	}

	helpers := map[string]json.RawMessage{}
	if raw, ok := config["credHelpers"]; ok && string(raw) != "null" {
		if err := json.Unmarshal(raw, &helpers); err != nil || helpers == nil {
			return false, "", fmt.Errorf("parsing Docker config %s: credHelpers must be a JSON object", configPath)
		}
	}
	if raw, ok := helpers[registryHost]; ok {
		var current string
		if err := json.Unmarshal(raw, &current); err != nil {
			return false, "", fmt.Errorf("parsing Docker config %s: credHelpers entry for %s must be a string", configPath, registryHost)
		}
		if current == "harness" {
			return false, "", nil
		}
	}

	backupPath := ""
	if exists {
		backupPath, err = backupFile(configPath, "docker-config")
		if err != nil {
			return false, "", fmt.Errorf("backing up Docker config: %w", err)
		}
	}
	helpers[registryHost] = json.RawMessage(`"harness"`)
	config["credHelpers"], err = json.Marshal(helpers)
	if err != nil {
		return false, "", fmt.Errorf("encoding Docker credHelpers: %w", err)
	}
	data, err = json.MarshalIndent(config, "", "  ")
	if err != nil {
		return false, "", fmt.Errorf("encoding Docker config: %w", err)
	}
	data = append(data, '\n')
	if err := os.MkdirAll(filepath.Dir(configPath), 0700); err != nil {
		return false, "", fmt.Errorf("creating Docker config directory: %w", err)
	}
	if err := atomicWrite(configPath, data, 0600); err != nil {
		return false, "", fmt.Errorf("writing Docker config: %w", err)
	}
	return true, backupPath, nil
}
