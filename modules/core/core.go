// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package core

import (
	"github.com/harness/cli/v3/modules/core/auth"
	"github.com/harness/cli/v3/modules/core/mgmt"
	"github.com/harness/cli/v3/pkg/registry"
)

const (
	// auth
	loginHandlerID        = "login"
	logoutHandlerID       = "logout"
	statusHandlerID       = "status"
	setHandlerID          = "set"
	envHandlerID          = "env"
	tokenHandlerID        = "token"
	fieldsHandlerID       = "fields"
	ssoRefreshHandlerID   = "sso_refresh"
	ssoStatusHandlerID    = "sso_status"
	debugSSOLogHandlerID  = "debug_sso_log"
	dockerHelperHandlerID = "docker_helper"
	profilesFetchFnID     = "profiles_fetch"

	// mgmt
	debugUpdateCheckHandlerID = "debug_update_check"
	versionHandlerID          = "version"
	askHandlerID              = "ask"
	installCLIHandlerID       = "install_cli"
	installModuleHandlerID    = "install_module"
	installPluginHandlerID    = "install_plugin"
	installMCPHandlerID       = "install_mcp"
	serveMCPHandlerID         = "serve_mcp"
	listModulesFetchFnID      = "list_modules_fetch"
	listPluginsFetchFnID      = "list_plugins_fetch"
	getModuleHandlerID        = "get_module"
	getPluginHandlerID        = "get_plugin"
	listNounsFetchFnID        = "list_nouns_fetch"
	getNounHandlerID          = "get_noun"
)

func ModuleInit(reg registry.ModuleRegistrar) {
	reg.RegisterWorkflow(loginHandlerID, auth.LoginHandler)
	reg.RegisterWorkflow(logoutHandlerID, auth.LogoutHandler)
	reg.RegisterWorkflow(statusHandlerID, auth.StatusHandler)
	reg.RegisterWorkflow(setHandlerID, auth.SetHandler)
	reg.RegisterWorkflow(envHandlerID, auth.EnvHandler)
	reg.RegisterWorkflow(tokenHandlerID, auth.TokenHandler)
	reg.RegisterWorkflow(fieldsHandlerID, auth.FieldsHandler)
	reg.RegisterWorkflow(ssoRefreshHandlerID, auth.SSORefreshHandler)
	reg.RegisterWorkflow(ssoStatusHandlerID, auth.SSOStatusHandler)
	reg.RegisterWorkflow(debugSSOLogHandlerID, auth.DebugSSOLogHandler)
	reg.RegisterWorkflow(dockerHelperHandlerID, auth.DockerHelperHandler)
	reg.RegisterFetchFn(profilesFetchFnID, auth.ProfilesFetchFn)
	reg.RegisterWorkflow(debugUpdateCheckHandlerID, mgmt.DebugUpdateCheckHandler)
	reg.RegisterWorkflow(versionHandlerID, mgmt.VersionHandler)
	reg.RegisterWorkflow(askHandlerID, mgmt.AskHandler)
	reg.RegisterWorkflow(installCLIHandlerID, mgmt.InstallCLIHandler)
	reg.RegisterWorkflow(installModuleHandlerID, mgmt.InstallModuleHandler)
	reg.RegisterWorkflow(installPluginHandlerID, mgmt.InstallPluginHandler)
	reg.RegisterWorkflow(installMCPHandlerID, mgmt.InstallMCPHandler)
	reg.RegisterWorkflow(serveMCPHandlerID, mgmt.ServeMCPHandler)
	reg.RegisterFetchFn(listModulesFetchFnID, mgmt.ListModulesFetchFn)
	reg.RegisterFetchFn(listPluginsFetchFnID, mgmt.ListPluginsFetchFn)
	reg.RegisterWorkflow(getModuleHandlerID, mgmt.GetModuleHandler)
	reg.RegisterWorkflow(getPluginHandlerID, mgmt.GetPluginHandler)
	reg.RegisterFetchFn(listNounsFetchFnID, mgmt.ListNounsFetchFn)
	reg.RegisterWorkflow(getNounHandlerID, mgmt.GetNounHandler)
}
