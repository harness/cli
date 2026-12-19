// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package vibeapps

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/harness/cli/v3/pkg/client"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/format"
)

const (
	getVibeappConfigWorkflowID    = "get_vibeapp_config"
	updateVibeappConfigWorkflowID = "update_vibeapp_config"
)

var vibeEnvironments = []string{"default", "preview", "production"}
var vibeSecretReference = regexp.MustCompile(`^(?:(?:account|org)\.)?[A-Za-z_][A-Za-z0-9_]{0,127}$`)

type vibeConfigBlocks struct {
	AppConfigs     map[string]any `json:"appConfigs" yaml:"appConfigs"`
	RuntimeConfigs map[string]any `json:"runtimeConfigs" yaml:"runtimeConfigs"`
	RuntimeSecrets map[string]any `json:"runtimeSecrets" yaml:"runtimeSecrets"`
}

type vibeWorkloadConfig struct {
	Env            string         `json:"env" yaml:"env"`
	AppConfigs     map[string]any `json:"appConfigs" yaml:"appConfigs"`
	RuntimeConfigs map[string]any `json:"runtimeConfigs" yaml:"runtimeConfigs"`
	RuntimeSecrets map[string]any `json:"runtimeSecrets" yaml:"runtimeSecrets"`
	Revision       int64          `json:"revision" yaml:"revision"`
	UpdatedAt      string         `json:"updatedAt" yaml:"updatedAt"`
	UpdatedBy      string         `json:"updatedBy" yaml:"updatedBy"`
}

type vibeWorkloadConfigRequest struct {
	Revision       int64          `json:"revision"`
	AppConfigs     map[string]any `json:"appConfigs"`
	RuntimeConfigs map[string]any `json:"runtimeConfigs"`
	RuntimeSecrets map[string]any `json:"runtimeSecrets"`
}

type vibeConfigChanges struct {
	file    *vibeConfigBlocks
	envVars map[string]string
	secrets map[string]string
	unsets  []string
}

func cloneVibeConfigMap(input map[string]any) map[string]any {
	output := make(map[string]any, len(input))
	for key, value := range input {
		output[key] = value
	}
	return output
}

func mergeVibeConfigMaps(stored, file map[string]any) map[string]any {
	merged := cloneVibeConfigMap(stored)
	for key, value := range file {
		merged[key] = value
	}
	return merged
}

func mergeVibeAppConfigMaps(stored, file map[string]any, nested bool) map[string]any {
	merged := cloneVibeConfigMap(stored)
	for key, value := range file {
		if nested && value == nil {
			delete(merged, key)
			continue
		}
		storedMap, storedIsMap := stored[key].(map[string]any)
		fileMap, fileIsMap := value.(map[string]any)
		if fileIsMap {
			if !storedIsMap {
				storedMap = nil
			}
			merged[key] = mergeVibeAppConfigMaps(storedMap, fileMap, true)
		} else {
			merged[key] = value
		}
	}
	return merged
}

func mergeVibeConfig(stored *vibeWorkloadConfig, changes vibeConfigChanges) vibeConfigBlocks {
	var file vibeConfigBlocks
	if changes.file != nil {
		file = *changes.file
	}
	merged := vibeConfigBlocks{
		AppConfigs:     mergeVibeAppConfigMaps(stored.AppConfigs, file.AppConfigs, false),
		RuntimeConfigs: mergeVibeConfigMaps(stored.RuntimeConfigs, file.RuntimeConfigs),
		RuntimeSecrets: mergeVibeConfigMaps(stored.RuntimeSecrets, file.RuntimeSecrets),
	}
	for key, value := range changes.envVars {
		merged.RuntimeConfigs[key] = value
	}
	for key, reference := range changes.secrets {
		merged.RuntimeSecrets[key] = reference
	}
	for _, key := range changes.unsets {
		if stored.Env == "default" {
			delete(merged.RuntimeConfigs, key)
		} else {
			merged.RuntimeConfigs[key] = nil
		}
	}
	return merged
}

func vibeConfigRequest(revision int64, blocks vibeConfigBlocks) vibeWorkloadConfigRequest {
	return vibeWorkloadConfigRequest{
		Revision:       revision,
		AppConfigs:     blocks.AppConfigs,
		RuntimeConfigs: blocks.RuntimeConfigs,
		RuntimeSecrets: blocks.RuntimeSecrets,
	}
}

func parseVibeRuntimeConfigFlag(raw string) (string, string, error) {
	key, value, found := strings.Cut(raw, "=")
	if !found || key == "" {
		return "", "", fmt.Errorf("invalid --env-var: expected K=V")
	}
	return key, value, nil
}

func parseVibeSecretFlag(raw string) (string, string, error) {
	key, reference, found := strings.Cut(raw, "=")
	if !found || key == "" {
		return "", "", fmt.Errorf("invalid --secret: expected K=<id>, K=org.<id>, or K=account.<id>")
	}
	if !vibeSecretReference.MatchString(reference) {
		return "", "", fmt.Errorf("invalid secret reference for %s: use <id>, org.<id>, or account.<id>; secret values are not accepted", key)
	}
	return key, reference, nil
}

func readVibeConfigFile(path string) (map[string]vibeConfigBlocks, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading config file %s: %w", path, err)
	}
	var configs map[string]vibeConfigBlocks
	if err := yaml.Unmarshal(data, &configs); err != nil {
		return nil, fmt.Errorf("parsing config file %s: %w", path, err)
	}
	for env, block := range configs {
		if env != "default" && env != "preview" && env != "production" {
			return nil, fmt.Errorf("config file %s has unknown environment %q: use default, preview, or production", path, env)
		}
		block.AppConfigs = normalizeVibeConfigMapNumbers(block.AppConfigs)
		block.RuntimeConfigs = normalizeVibeConfigMapNumbers(block.RuntimeConfigs)
		block.RuntimeSecrets = normalizeVibeConfigMapNumbers(block.RuntimeSecrets)
		configs[env] = block
	}
	return configs, nil
}

func normalizeVibeConfigMapNumbers(input map[string]any) map[string]any {
	if input == nil {
		return nil
	}
	return normalizeVibeConfigNumbers(input).(map[string]any)
}

func normalizeVibeConfigNumbers(value any) any {
	switch value := value.(type) {
	case int:
		return json.Number(strconv.FormatInt(int64(value), 10))
	case int8:
		return json.Number(strconv.FormatInt(int64(value), 10))
	case int16:
		return json.Number(strconv.FormatInt(int64(value), 10))
	case int32:
		return json.Number(strconv.FormatInt(int64(value), 10))
	case int64:
		return json.Number(strconv.FormatInt(value, 10))
	case uint:
		return json.Number(strconv.FormatUint(uint64(value), 10))
	case uint8:
		return json.Number(strconv.FormatUint(uint64(value), 10))
	case uint16:
		return json.Number(strconv.FormatUint(uint64(value), 10))
	case uint32:
		return json.Number(strconv.FormatUint(uint64(value), 10))
	case uint64:
		return json.Number(strconv.FormatUint(value, 10))
	case map[string]any:
		for key, nested := range value {
			value[key] = normalizeVibeConfigNumbers(nested)
		}
	case []any:
		for i, nested := range value {
			value[i] = normalizeVibeConfigNumbers(nested)
		}
	}
	return value
}

func readVibeUpdateChanges(ctx *cmdctx.Ctx) (vibeConfigChanges, error) {
	changes := vibeConfigChanges{envVars: map[string]string{}, secrets: map[string]string{}}
	path := cmdctx.GetString(ctx.FlagValues, "config-file")
	if path != "" {
		configs, err := readVibeConfigFile(path)
		if err != nil {
			return changes, err
		}
		env := cmdctx.GetString(ctx.FlagValues, "env")
		block, found := configs[env]
		if !found {
			return changes, fmt.Errorf("config file %s has no %q block, required by --env %s", path, env, env)
		}
		changes.file = &block
	}
	for _, raw := range cmdctx.GetStringSlice(ctx.FlagValues, "env-var") {
		key, value, err := parseVibeRuntimeConfigFlag(raw)
		if err != nil {
			return changes, err
		}
		changes.envVars[key] = value
	}
	for _, raw := range cmdctx.GetStringSlice(ctx.FlagValues, "secret") {
		key, reference, err := parseVibeSecretFlag(raw)
		if err != nil {
			return changes, err
		}
		changes.secrets[key] = reference
	}
	for _, key := range cmdctx.GetStringSlice(ctx.FlagValues, "unset") {
		if key == "" {
			return changes, fmt.Errorf("invalid --unset: environment variable name must not be empty")
		}
		changes.unsets = append(changes.unsets, key)
	}
	return changes, nil
}

func readVibeDeployConfigs(ctx *cmdctx.Ctx) (map[string]vibeConfigBlocks, bool, error) {
	path := cmdctx.GetString(ctx.FlagValues, "config-file")
	envVars := cmdctx.GetStringSlice(ctx.FlagValues, "env-var")
	secretFlags := cmdctx.GetStringSlice(ctx.FlagValues, "secret")
	requested := path != "" || len(envVars) > 0 || len(secretFlags) > 0
	if !requested {
		return nil, false, nil
	}
	configs := map[string]vibeConfigBlocks{}
	if path != "" {
		var err error
		configs, err = readVibeConfigFile(path)
		if err != nil {
			return nil, false, err
		}
	}
	base := configs["default"]
	if base.RuntimeConfigs == nil {
		base.RuntimeConfigs = map[string]any{}
	}
	if base.RuntimeSecrets == nil {
		base.RuntimeSecrets = map[string]any{}
	}
	for _, raw := range envVars {
		key, value, err := parseVibeRuntimeConfigFlag(raw)
		if err != nil {
			return nil, false, err
		}
		base.RuntimeConfigs[key] = value
	}
	for _, raw := range secretFlags {
		key, reference, err := parseVibeSecretFlag(raw)
		if err != nil {
			return nil, false, err
		}
		base.RuntimeSecrets[key] = reference
	}
	configs["default"] = base
	return configs, true, nil
}

func primaryVibeWorkload(ctx *cmdctx.Ctx, spaceID, appID string) (string, error) {
	raw, err := getVibeJSON(ctx, spacePath(spaceID)+"/apps/"+appID+"/workloads")
	if err != nil {
		return "", fmt.Errorf("finding the app's primary workload: %w", err)
	}
	var page struct {
		Content []struct {
			ID string `json:"id"`
		} `json:"content"`
	}
	if err := decodeInto(raw, &page); err != nil {
		return "", fmt.Errorf("parsing workload list: %w", err)
	}
	if len(page.Content) == 0 {
		return "", fmt.Errorf("app %s has no primary workload; onboard the app before reading or changing its config", appID)
	}
	if len(page.Content) != 1 || page.Content[0].ID == "" {
		return "", fmt.Errorf("app %s did not return exactly one primary workload", appID)
	}
	return page.Content[0].ID, nil
}

func requestVibeWorkloadConfig(ctx *cmdctx.Ctx, method, path string, body any) ([]byte, error) {
	var requestBody any
	contentType := ""
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("encoding workload config: %w", err)
		}
		requestBody = string(encoded)
		contentType = "application/json"
	}
	apiClient := client.New(ctx)
	apiClient.NoAccountID = true
	resp, err := apiClient.DoRaw(client.Request{Method: method, Path: path, Body: requestBody, BodyContentType: contentType})
	if err != nil {
		return nil, decodeVibeError(err)
	}
	defer resp.Body.Close()
	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("reading API response: %w", err)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, decodeVibeError(&client.APIError{
			Status: resp.StatusCode,
			Msg:    client.APIErrorMessage(resp.StatusCode, responseBody),
			Method: method,
			URL:    resp.Request.URL.String(),
			Header: resp.Header,
			Body:   responseBody,
		})
	}
	return responseBody, nil
}

func decodeVibeWorkloadConfig(data []byte, config *vibeWorkloadConfig) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	return decoder.Decode(config)
}

func fetchVibeWorkloadConfig(ctx *cmdctx.Ctx, path string) (*vibeWorkloadConfig, error) {
	raw, err := requestVibeWorkloadConfig(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	var config vibeWorkloadConfig
	if err := decodeVibeWorkloadConfig(raw, &config); err != nil {
		return nil, fmt.Errorf("parsing workload config: %w", err)
	}
	if config.AppConfigs == nil {
		config.AppConfigs = map[string]any{}
	}
	if config.RuntimeConfigs == nil {
		config.RuntimeConfigs = map[string]any{}
	}
	if config.RuntimeSecrets == nil {
		config.RuntimeSecrets = map[string]any{}
	}
	return &config, nil
}

func vibeWorkloadConfigPath(spaceID, appID, workloadID, env string) string {
	return spacePath(spaceID) + "/apps/" + appID + "/workloads/" + workloadID + "/config/" + env
}

func fetchVibeappConfigs(ctx *cmdctx.Ctx) (any, error) {
	spaceID := cmdctx.GetString(ctx.FlagValues, "space")
	workloadID, err := primaryVibeWorkload(ctx, spaceID, ctx.Id)
	if err != nil {
		return nil, err
	}
	env := cmdctx.GetString(ctx.FlagValues, "env")
	environments := []string{env}
	if env == "" {
		environments = vibeEnvironments
	}
	configs := make([]vibeWorkloadConfig, 0, len(environments))
	for _, name := range environments {
		config, err := fetchVibeWorkloadConfig(ctx, vibeWorkloadConfigPath(spaceID, ctx.Id, workloadID, name))
		if err != nil {
			return nil, fmt.Errorf("reading %s config: %w", name, err)
		}
		configs = append(configs, *config)
	}
	if env != "" {
		return configs[0], nil
	}
	return configs, nil
}

type vibeYAMLNumber string

func (number vibeYAMLNumber) MarshalYAML() (any, error) {
	tag := "!!int"
	if strings.ContainsAny(string(number), ".eE") {
		tag = "!!float"
	}
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: string(number)}, nil
}

func vibeConfigYAMLNumbers(value any) any {
	switch value := value.(type) {
	case json.Number:
		return vibeYAMLNumber(value.String())
	case map[string]any:
		for key, nested := range value {
			value[key] = vibeConfigYAMLNumbers(nested)
		}
	case []any:
		for i, nested := range value {
			value[i] = vibeConfigYAMLNumbers(nested)
		}
	}
	return value
}

func vibeConfigForYAML(result any) any {
	prepare := func(config vibeWorkloadConfig) vibeWorkloadConfig {
		config.AppConfigs = vibeConfigYAMLNumbers(config.AppConfigs).(map[string]any)
		config.RuntimeConfigs = vibeConfigYAMLNumbers(config.RuntimeConfigs).(map[string]any)
		config.RuntimeSecrets = vibeConfigYAMLNumbers(config.RuntimeSecrets).(map[string]any)
		return config
	}
	switch configs := result.(type) {
	case vibeWorkloadConfig:
		return prepare(configs)
	case []vibeWorkloadConfig:
		for i, config := range configs {
			configs[i] = prepare(config)
		}
	}
	return result
}

func renderVibeappConfigs(ctx *cmdctx.Ctx, result any) error {
	formattedResult := result
	if ctx.FormatFlags.Format == "yaml" {
		formattedResult = vibeConfigForYAML(result)
	}
	return format.FormatSingleOutput(ctx.FormatFlags, ctx.IsPty, formattedResult, "it", "it", nil,
		func(w io.Writer, _ cmdctx.DataAccessor) error {
			data, err := yaml.Marshal(vibeConfigForYAML(result))
			if err != nil {
				return fmt.Errorf("formatting workload config: %w", err)
			}
			_, err = w.Write(data)
			return err
		}, nil)
}

func getVibeappConfigWorkflow(ctx *cmdctx.Ctx) error {
	result, err := fetchVibeappConfigs(ctx)
	if err != nil {
		return err
	}
	return renderVibeappConfigs(ctx, result)
}

func replaceVibeWorkloadConfig(ctx *cmdctx.Ctx, path string, changes vibeConfigChanges, out io.Writer) error {
	for attempt := 0; attempt < 2; attempt++ {
		stored, err := fetchVibeWorkloadConfig(ctx, path)
		if err != nil {
			return fmt.Errorf("reading current config: %w", err)
		}
		merged := mergeVibeConfig(stored, changes)
		raw, err := requestVibeWorkloadConfig(ctx, http.MethodPut, path, vibeConfigRequest(stored.Revision, merged))
		if isVibeErrorCode(err, "stale_version") && attempt == 0 {
			fmt.Fprintln(out, "Config changed concurrently; re-reading and retrying once.")
			continue
		}
		if err != nil {
			return fmt.Errorf("replacing %s config: %w", stored.Env, err)
		}
		var updated vibeWorkloadConfig
		if err := decodeVibeWorkloadConfig(raw, &updated); err != nil {
			return fmt.Errorf("parsing updated workload config: %w", err)
		}
		fmt.Fprintf(out, "Updated %s config to revision %d.\n", updated.Env, updated.Revision)
		fmt.Fprintln(out, "Config takes effect on the next deploy.")
		return nil
	}
	return fmt.Errorf("replacing config failed after one stale_version retry")
}

func updateVibeappConfig(ctx *cmdctx.Ctx, out io.Writer) error {
	changes, err := readVibeUpdateChanges(ctx)
	if err != nil {
		return err
	}
	spaceID := cmdctx.GetString(ctx.FlagValues, "space")
	workloadID, err := primaryVibeWorkload(ctx, spaceID, ctx.Id)
	if err != nil {
		return err
	}
	env := cmdctx.GetString(ctx.FlagValues, "env")
	return replaceVibeWorkloadConfig(ctx, vibeWorkloadConfigPath(spaceID, ctx.Id, workloadID, env), changes, out)
}

func updateVibeappConfigWorkflow(ctx *cmdctx.Ctx) error {
	err := updateVibeappConfig(ctx, os.Stdout)
	if errors.Is(err, client.ErrRequestPreviewed) {
		return nil
	}
	return err
}
