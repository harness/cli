// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package har

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/hbase"
)

const (
	configureRegistryDockerHandlerID = "configure_registry_docker"
	dockerCredentialHelperName       = "harness"
)

var (
	dockerConfigBackupFile  = backupFile
	dockerConfigAtomicWrite = atomicWrite
)

func configureDocker(ctx *cmdctx.Ctx) error {
	resolved, err := auth.Load(cmdctx.GetString(ctx.FlagValues, "profile"))
	if err != nil {
		return fmt.Errorf("resolving the selected profile: %w", err)
	}
	profileName := strings.TrimPrefix(resolved.Source, "profile:")
	if profileName == "" || auth.IsReservedProfileName(profileName) {
		profileName = "default"
	}
	loginCommand := fmt.Sprintf("harness --profile %s auth login --sso --overwrite", profileName)
	if !strings.HasPrefix(resolved.Source, "profile:") || resolved.AuthType != auth.AuthTypeSSO {
		return fmt.Errorf("Docker credential helper configuration requires a saved SSO profile; run '%s' to select and save one", loginCommand)
	}
	if !resolved.HasSavedRegistryURL {
		return fmt.Errorf("profile %q has no saved registry_url; run '%s' to save the discovered registry URL", profileName, loginCommand)
	}
	registry, err := auth.ParseRegistryAuthority(resolved.RegistryURL)
	if err != nil {
		return fmt.Errorf("profile %q has an unusable saved registry_url (%v); run '%s' to save a usable registry URL", profileName, err, loginCommand)
	}
	host := registry.Host()

	dockerDir := os.Getenv("DOCKER_CONFIG")
	if dockerDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return fmt.Errorf("getting home directory: %w", err)
		}
		dockerDir = filepath.Join(home, ".docker")
	}
	configPath := filepath.Join(dockerDir, "config.json")
	original, err := os.ReadFile(configPath)
	exists := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("reading Docker config: %w", err)
	}

	perm := os.FileMode(0600)
	config := make(map[string]json.RawMessage)
	if exists {
		info, err := os.Stat(configPath)
		if err != nil {
			return fmt.Errorf("reading Docker config metadata: %w", err)
		}
		perm = info.Mode().Perm()
		// Docker accepts an empty config file.
		if len(bytes.TrimSpace(original)) > 0 {
			config, err = decodeDockerJSONObject(original, "Docker config")
			if err != nil {
				return err
			}
		}
	}

	helpers := make(map[string]json.RawMessage)
	if raw, ok := config["credHelpers"]; ok {
		helpers, err = decodeDockerJSONObject(raw, "Docker config credHelpers")
		if err != nil {
			return err
		}
	}
	for name, raw := range helpers {
		if _, err := decodeDockerCredentialHelper(raw); err != nil {
			return fmt.Errorf("Docker config credHelpers entry %q must be a string", name)
		}
	}
	if _, err := exec.LookPath("docker-credential-" + dockerCredentialHelperName); err != nil {
		return fmt.Errorf("docker-credential-%s is not on PATH, so Docker cannot run it; run 'harness install cli --core-only' (Homebrew: 'brew upgrade --cask %s') or see docs/manual-install.md, then retry", dockerCredentialHelperName, hbase.BrewCaskRef)
	}
	if raw, ok := helpers[host]; ok {
		helper, _ := decodeDockerCredentialHelper(raw)
		if helper == dockerCredentialHelperName {
			fmt.Printf("Docker credential helper already configured for %s (%s)\n", host, configPath)
			warnIfHelperUsesOtherProfile(resolved.Source, profileName)
			return nil
		}
	}

	encodedHelper, err := json.Marshal(dockerCredentialHelperName)
	if err != nil {
		return fmt.Errorf("encoding Docker credential helper: %w", err)
	}
	helpers[host] = encodedHelper
	config["credHelpers"], err = json.Marshal(helpers)
	if err != nil {
		return fmt.Errorf("encoding Docker credential helpers: %w", err)
	}
	content, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding Docker config: %w", err)
	}
	content = append(content, '\n')

	if err := os.MkdirAll(dockerDir, 0700); err != nil {
		return fmt.Errorf("creating Docker config directory: %w", err)
	}
	backupPath, err := dockerConfigBackupFile(configPath, "docker-config")
	if err != nil {
		return fmt.Errorf("backing up Docker config: %w", err)
	}
	// Like Docker, write through a symlinked config instead of replacing the link.
	writePath := configPath
	if target, err := filepath.EvalSymlinks(configPath); err == nil {
		writePath = target
	}
	if err := dockerConfigAtomicWrite(writePath, content, perm); err != nil {
		return fmt.Errorf("writing Docker config: %w", err)
	}
	if backupPath != "" {
		fmt.Printf("Backed up existing Docker config → %s\n", backupPath)
	}
	fmt.Printf("Configured Docker credential helper %q for %s (%s)\n", dockerCredentialHelperName, host, configPath)
	warnIfHelperUsesOtherProfile(resolved.Source, profileName)
	return nil
}

// Docker runs the helper without --profile, so it resolves the profile from its environment alone.
func warnIfHelperUsesOtherProfile(source, profileName string) {
	if helper, err := auth.Load(""); err == nil && helper.Source == source {
		return
	}
	fmt.Fprintf(os.Stderr, "Warning: Docker runs the credential helper without --profile, so it will not use profile %q. Set HARNESS_PROFILE=%s where Docker runs.\n", profileName, profileName)
}

func decodeDockerCredentialHelper(raw json.RawMessage) (string, error) {
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", err
	}
	helper, ok := value.(string)
	if !ok {
		return "", errors.New("credential helper is not a string")
	}
	return helper, nil
}

func decodeDockerJSONObject(data []byte, description string) (map[string]json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	token, err := decoder.Token()
	if err != nil {
		return nil, fmt.Errorf("parsing %s: %w", description, err)
	}
	if delimiter, ok := token.(json.Delim); !ok || delimiter != '{' {
		return nil, fmt.Errorf("%s must be a JSON object", description)
	}
	object := make(map[string]json.RawMessage)
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, fmt.Errorf("parsing %s: %w", description, err)
		}
		name, ok := token.(string)
		if !ok {
			return nil, fmt.Errorf("parsing %s: object key is not a string", description)
		}
		if _, exists := object[name]; exists {
			return nil, fmt.Errorf("%s contains duplicate key %q", description, name)
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("parsing %s field %q: %w", description, name, err)
		}
		object[name] = value
	}
	if _, err := decoder.Token(); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", description, err)
	}
	if err := decoder.Decode(new(json.RawMessage)); !errors.Is(err, io.EOF) {
		if err == nil {
			return nil, fmt.Errorf("%s must contain exactly one JSON object", description)
		}
		return nil, fmt.Errorf("parsing %s: %w", description, err)
	}
	return object, nil
}
