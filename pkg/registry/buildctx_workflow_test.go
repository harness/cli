// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package registry

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/harness/cli/v3/pkg/client"
	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/exprenv"
	"github.com/harness/cli/v3/pkg/spec"
)

func buildWorkflowTestCmd(t *testing.T, r *Registry, cs *spec.CommandSpec) *cobra.Command {
	t.Helper()
	cmd := &cobra.Command{Use: cs.Command}
	r.bindWorkflowCmd(cmd, cs, func(*cmdctx.Ctx) error { return nil })
	cmd.Flags().Float64("timeout", 0, "Command timeout in seconds")
	return cmd
}

func registerWorkflowNoun(t *testing.T, r *Registry, noun string) {
	t.Helper()
	if err := r.RegisterNoun(spec.NounDef{Noun: noun, NounAliases: []string{noun + "s"}}); err != nil {
		t.Fatalf("RegisterNoun %q: %v", noun, err)
	}
}

func registerWorkflowExecute(t *testing.T, r *Registry, noun string, cs *spec.CommandSpec) string {
	t.Helper()
	registerWorkflowNoun(t, r, noun)
	wfID := "test:" + noun
	r.RegisterWorkflow(wfID, func(*cmdctx.Ctx) error { return nil })
	cs.Command = "execute " + noun
	cs.Verb = VerbExecute
	cs.VerbHandler = VerbExecute
	cs.Noun = noun
	cs.Module = "test"
	cs.HandlerType = spec.HandlerWorkflow
	cs.WorkflowID = wfID
	cs.NoAuth = true
	if err := r.Register(cs); err != nil {
		t.Fatalf("Register execute %s: %v", noun, err)
	}
	return wfID
}

func TestBuildCtx_WorkflowFormatFlags(t *testing.T) {
	r := New()
	registerWorkflowExecute(t, r, "fmtthing", &spec.CommandSpec{})
	cs := r.GetSpec(VerbExecute, "fmtthing")

	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{
			name:    "json and yaml mutually exclusive",
			args:    []string{"--json", "--yaml"},
			wantErr: "--json and --yaml are mutually exclusive",
		},
		{
			name:    "json and format mutually exclusive",
			args:    []string{"--json", "--format", "table"},
			wantErr: "--json/--yaml and --format are mutually exclusive",
		},
		{
			name:    "yaml and format mutually exclusive",
			args:    []string{"--yaml", "--format", "json"},
			wantErr: "--json/--yaml and --format are mutually exclusive",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := buildWorkflowTestCmd(t, r, cs)
			addFlag(cmd.Flags(), specYaml)
			cmd.SetArgs(tt.args)
			if err := cmd.ParseFlags(tt.args); err != nil {
				t.Fatalf("ParseFlags: %v", err)
			}
			_, err := buildCtx(cmd, cs, nil, r)
			if err == nil {
				t.Fatal("buildCtx() = nil, want error")
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("buildCtx() error %q does not contain %q", err, tt.wantErr)
			}
		})
	}

	t.Run("fields and json mutually exclusive", func(t *testing.T) {
		cmd := buildWorkflowTestCmd(t, r, cs)
		addFlag(cmd.Flags(), specFields)
		flagArgs := []string{"--fields", "name", "--json"}
		if err := cmd.ParseFlags(flagArgs); err != nil {
			t.Fatalf("ParseFlags: %v", err)
		}
		_, err := buildCtx(cmd, cs, nil, r)
		if err == nil {
			t.Fatal("buildCtx() = nil, want error")
		}
		if !strings.Contains(err.Error(), "--fields and --json/--yaml are mutually exclusive") {
			t.Fatalf("buildCtx() error %q missing expected substring", err)
		}
	})

}

func TestBuildCtx_WorkflowTimeout(t *testing.T) {
	r := New()
	registerWorkflowExecute(t, r, "timeoutthing", &spec.CommandSpec{})
	cs := r.GetSpec(VerbExecute, "timeoutthing")
	cmd := buildWorkflowTestCmd(t, r, cs)
	if err := cmd.ParseFlags([]string{"--timeout", "-1"}); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}
	_, err := buildCtx(cmd, cs, []string{"id"}, r)
	if err == nil {
		t.Fatal("buildCtx() = nil, want error")
	}
	if !strings.Contains(err.Error(), "--timeout must be >= 0") {
		t.Fatalf("buildCtx() error %q missing expected substring", err)
	}
}

func TestBuildCtx_WorkflowMissingRequiredID(t *testing.T) {
	r := New()
	registerWorkflowExecute(t, r, "missingid", &spec.CommandSpec{})
	cs := r.GetSpec(VerbExecute, "missingid")
	cmd := buildWorkflowTestCmd(t, r, cs)
	_, err := buildCtx(cmd, cs, nil, r)
	if err == nil {
		t.Fatal("buildCtx() = nil, want error")
	}
	if !strings.Contains(err.Error(), "requires a positional") {
		t.Fatalf("buildCtx() error %q missing expected substring", err)
	}
}

func TestBuildCtx_ExecuteNoIdAllowsIdOptional(t *testing.T) {
	// RequiresId verb (execute) with NoId+AllowsId: omitting the id is fine, ctx.Id stays empty.
	r := New()
	registerWorkflowExecute(t, r, "noidallows", &spec.CommandSpec{NoId: true, AllowsId: true})
	cs := r.GetSpec(VerbExecute, "noidallows")
	cmd := buildWorkflowTestCmd(t, r, cs)
	ctx, err := buildCtx(cmd, cs, nil, r)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ctx.Id != "" {
		t.Fatalf("ctx.Id = %q, want empty", ctx.Id)
	}
}

func TestBuildCtx_ExecuteNoIdAllowsIdPopulated(t *testing.T) {
	// RequiresId verb (execute) with NoId+AllowsId: passing a positional id still populates ctx.Id.
	r := New()
	registerWorkflowExecute(t, r, "noidallows2", &spec.CommandSpec{NoId: true, AllowsId: true})
	cs := r.GetSpec(VerbExecute, "noidallows2")
	cmd := buildWorkflowTestCmd(t, r, cs)
	ctx, err := buildCtx(cmd, cs, []string{"foo"}, r)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ctx.Id != "foo" {
		t.Fatalf("ctx.Id = %q, want %q", ctx.Id, "foo")
	}
}

func registerWorkflowMigrate(t *testing.T, r *Registry, from, to string) *spec.CommandSpec {
	t.Helper()
	wfID := "test:migrate:" + from + ":" + to
	r.RegisterWorkflow(wfID, func(*cmdctx.Ctx) error { return nil })
	cs := &spec.CommandSpec{
		Command:     "migrate " + from + ":" + to,
		Verb:        VerbMigrate,
		Noun:        from,
		NounTo:      to,
		Module:      "test",
		HandlerType: spec.HandlerWorkflow,
		WorkflowID:  wfID,
		NoAuth:      true,
	}
	if err := r.Register(cs); err != nil {
		t.Fatalf("Register migrate %s:%s: %v", from, to, err)
	}
	return cs
}

func TestBuildCtx_MigratePopulatesFromTo(t *testing.T) {
	r := New()
	cs := registerWorkflowMigrate(t, r, "github_organization", "repository")
	cmd := buildWorkflowTestCmd(t, r, cs)
	if err := cmd.ParseFlags([]string{"--from", "my-org", "--to", "my-project"}); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}
	ctx, err := buildCtx(cmd, cs, nil, r)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ctx.MigrateFrom != "my-org" || ctx.MigrateTo != "my-project" {
		t.Fatalf("ctx.MigrateFrom/MigrateTo = %q/%q, want %q/%q", ctx.MigrateFrom, ctx.MigrateTo, "my-org", "my-project")
	}
	if ctx.Id != "" {
		t.Fatalf("ctx.Id = %q, want empty (migrate has no positional id)", ctx.Id)
	}
}

func TestBuildCtx_MigrateToOptional(t *testing.T) {
	r := New()
	cs := registerWorkflowMigrate(t, r, "jfrog_registry", "registry")
	cmd := buildWorkflowTestCmd(t, r, cs)
	if err := cmd.ParseFlags([]string{"--from", "my-jfrog"}); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}
	ctx, err := buildCtx(cmd, cs, nil, r)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ctx.MigrateFrom != "my-jfrog" || ctx.MigrateTo != "" {
		t.Fatalf("ctx.MigrateFrom/MigrateTo = %q/%q, want %q/%q", ctx.MigrateFrom, ctx.MigrateTo, "my-jfrog", "")
	}
}

func TestBuildCtx_MigrateRejectsPositional(t *testing.T) {
	r := New()
	cs := registerWorkflowMigrate(t, r, "scm_bundle", "repository")
	cmd := buildWorkflowTestCmd(t, r, cs)
	_, err := buildCtx(cmd, cs, []string{"unexpected"}, r)
	if err == nil {
		t.Fatal("buildCtx() = nil, want error")
	}
	if !strings.Contains(err.Error(), "does not take a positional argument") {
		t.Fatalf("buildCtx() error %q missing expected substring", err)
	}
}

func TestBuildCtx_ProvidedFlags(t *testing.T) {
	r := New()
	registerWorkflowExecute(t, r, "providedflags", &spec.CommandSpec{
		Flags: []spec.Flag{
			{Name: "comment"},
			{Name: "mode", Default: "auto"},
			{Name: "enabled", IsBool: true},
		},
	})
	cs := r.GetSpec(VerbExecute, "providedflags")
	tests := []struct {
		name string
		args []string
		want map[string]bool
	}{
		{"omitted with defaults", nil, nil},
		{"empty string supplied", []string{"--comment="}, map[string]bool{"comment": true}},
		{"default overridden with empty", []string{"--mode="}, map[string]bool{"mode": true}},
		{"explicit false", []string{"--enabled=false"}, map[string]bool{"enabled": true}},
		{"multiple supplied", []string{"--comment=hello", "--mode=manual"}, map[string]bool{"comment": true, "mode": true}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cmd := buildWorkflowTestCmd(t, r, cs)
			if err := cmd.ParseFlags(tc.args); err != nil {
				t.Fatalf("ParseFlags: %v", err)
			}
			ctx, err := buildCtx(cmd, cs, []string{"my-id"}, r)
			if err != nil {
				t.Fatalf("buildCtx: %v", err)
			}
			for _, flag := range cs.Flags {
				if got, exists := ctx.ProvidedFlags[flag.Name]; !exists || got != tc.want[flag.Name] {
					t.Errorf("ProvidedFlags[%q] = (%t, %t), want (%t, true)", flag.Name, got, exists, tc.want[flag.Name])
				}
			}
			if _, exists := ctx.ProvidedFlags["timeout"]; !exists {
				t.Error("omitted core flag timeout should have a false presence entry")
			}
			if got := ctx.FlagValues["mode"]; !ctx.ProvidedFlags["mode"] && got != "auto" {
				t.Errorf("omitted mode = %v, want default auto", got)
			}
		})
	}
}

func TestBuildCtx_WorkflowRequiredFlag(t *testing.T) {
	r := New()
	registerWorkflowExecute(t, r, "reqflag", &spec.CommandSpec{
		Flags: []spec.Flag{
			{Name: "method", Required: true, Description: "install method"},
		},
	})
	cs := r.GetSpec(VerbExecute, "reqflag")
	cmd := buildWorkflowTestCmd(t, r, cs)
	_, err := buildCtx(cmd, cs, []string{"my-id"}, r)
	if err == nil {
		t.Fatal("buildCtx() = nil, want error")
	}
	if !strings.Contains(err.Error(), "flag --method is required") {
		t.Fatalf("buildCtx() error %q missing expected substring", err)
	}
}

func TestBuildCtx_WorkflowRequiredArrayFlag(t *testing.T) {
	r := New()
	registerWorkflowExecute(t, r, "reqarrayflag", &spec.CommandSpec{
		Flags: []spec.Flag{
			{Name: "keys", Required: true, IsArray: true, Description: "keys to remove"},
		},
	})
	cs := r.GetSpec(VerbExecute, "reqarrayflag")

	t.Run("missing", func(t *testing.T) {
		cmd := buildWorkflowTestCmd(t, r, cs)
		_, err := buildCtx(cmd, cs, []string{"my-id"}, r)
		if err == nil {
			t.Fatal("buildCtx() = nil, want error")
		}
		if !strings.Contains(err.Error(), "flag --keys is required") {
			t.Fatalf("buildCtx() error %q missing expected substring", err)
		}
	})

	t.Run("provided", func(t *testing.T) {
		cmd := buildWorkflowTestCmd(t, r, cs)
		if err := cmd.ParseFlags([]string{"--keys", "key-one,key-two"}); err != nil {
			t.Fatalf("ParseFlags: %v", err)
		}
		if _, err := buildCtx(cmd, cs, []string{"my-id"}, r); err != nil {
			t.Fatalf("buildCtx() = %v, want no error", err)
		}
	})
}

func TestBuildCtx_WorkflowIdPartsTooMany(t *testing.T) {
	r := New()
	registerWorkflowExecute(t, r, "cluster", &spec.CommandSpec{
		IdParts: 2,
		IdLabel: "<agent/cluster_id>",
	})
	cs := r.GetSpec(VerbExecute, "cluster")
	cmd := buildWorkflowTestCmd(t, r, cs)
	_, err := buildCtx(cmd, cs, []string{"agent/cluster/extra"}, r)
	if err == nil {
		t.Fatal("buildCtx() = nil, want error")
	}
	if !strings.Contains(err.Error(), "exactly 2 parts") {
		t.Fatalf("buildCtx() error %q missing expected substring", err)
	}
}

func TestBuildCtx_WorkflowIdSlashNotAllowed(t *testing.T) {
	r := New()
	registerWorkflowExecute(t, r, "noslash", &spec.CommandSpec{})
	cs := r.GetSpec(VerbExecute, "noslash")
	cmd := buildWorkflowTestCmd(t, r, cs)
	_, err := buildCtx(cmd, cs, []string{"foo/bar"}, r)
	if err == nil {
		t.Fatal("buildCtx() = nil, want error")
	}
	if !strings.Contains(err.Error(), "must not contain '/'") {
		t.Fatalf("buildCtx() error %q missing expected substring", err)
	}
}

func TestBuildCtx_WorkflowIdSlashAllowed(t *testing.T) {
	// IdAllowSlash=true: slashes in id are permitted, validateIdParts returns nil.
	r := New()
	registerWorkflowExecute(t, r, "slashok", &spec.CommandSpec{IdAllowSlash: true})
	cs := r.GetSpec(VerbExecute, "slashok")
	cmd := buildWorkflowTestCmd(t, r, cs)
	ctx, err := buildCtx(cmd, cs, []string{"foo/bar/baz"}, r)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ctx.Id != "foo/bar/baz" {
		t.Fatalf("ctx.Id = %q, want %q", ctx.Id, "foo/bar/baz")
	}
}

func TestBuildCtx_WorkflowFieldsAndFormatMutuallyExclusive(t *testing.T) {
	r := New()
	registerWorkflowExecute(t, r, "fmtfields2", &spec.CommandSpec{})
	cs := r.GetSpec(VerbExecute, "fmtfields2")
	cmd := buildWorkflowTestCmd(t, r, cs)
	addFlag(cmd.Flags(), specFields)
	if err := cmd.ParseFlags([]string{"--fields", "name", "--format", "table"}); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}
	_, err := buildCtx(cmd, cs, nil, r)
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "--fields and --format are mutually exclusive") {
		t.Fatalf("error = %q, want substring", err)
	}
}

func TestBuildCtx_WorkflowYamlSetsFormat(t *testing.T) {
	// --yaml with no conflicting flags should succeed and set FormatFlags.Format="yaml".
	r := New()
	registerWorkflowExecute(t, r, "yamlfmt", &spec.CommandSpec{})
	cs := r.GetSpec(VerbExecute, "yamlfmt")
	cmd := buildWorkflowTestCmd(t, r, cs)
	addFlag(cmd.Flags(), specYaml)
	if err := cmd.ParseFlags([]string{"--yaml"}); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}
	ctx, err := buildCtx(cmd, cs, []string{"myid"}, r)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ctx.FormatFlags.Format != "yaml" {
		t.Fatalf("FormatFlags.Format = %q, want %q", ctx.FormatFlags.Format, "yaml")
	}
}

func TestBuildCtx_WorkflowJsonSetsFormat(t *testing.T) {
	r := New()
	registerWorkflowExecute(t, r, "jsonfmt", &spec.CommandSpec{})
	cs := r.GetSpec(VerbExecute, "jsonfmt")
	cmd := buildWorkflowTestCmd(t, r, cs)
	if err := cmd.ParseFlags([]string{"--json"}); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}
	ctx, err := buildCtx(cmd, cs, []string{"myid"}, r)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ctx.FormatFlags.Format != "json" {
		t.Fatalf("FormatFlags.Format = %q, want %q", ctx.FormatFlags.Format, "json")
	}
}

func TestBuildCtx_WorkflowRequiredFlagWithCompletionValues(t *testing.T) {
	// Required flag with CompletionValues produces "(val1, val2)" hint in the error.
	r := New()
	registerWorkflowExecute(t, r, "reqcomp", &spec.CommandSpec{
		Flags: []spec.Flag{
			{Name: "env", Required: true, Description: "target env", CompletionValues: []string{"dev", "prod"}},
		},
	})
	cs := r.GetSpec(VerbExecute, "reqcomp")
	cmd := buildWorkflowTestCmd(t, r, cs)
	_, err := buildCtx(cmd, cs, []string{"my-id"}, r)
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "dev") || !strings.Contains(err.Error(), "prod") {
		t.Fatalf("error = %q, want completion values in message", err)
	}
}

// ---- List verb: AllowsParentId ----

// registerWorkflowList registers a list-verb workflow spec for the given noun.
func registerWorkflowList(t *testing.T, r *Registry, noun string, cs *spec.CommandSpec) {
	t.Helper()
	registerWorkflowNoun(t, r, noun)
	wfID := "test:list:" + noun
	r.RegisterWorkflow(wfID, func(*cmdctx.Ctx) error { return nil })
	cs.Command = "list " + noun
	cs.Verb = VerbList
	cs.VerbHandler = VerbList
	cs.Noun = noun
	cs.Module = "test"
	cs.HandlerType = spec.HandlerWorkflow
	cs.WorkflowID = wfID
	cs.NoAuth = true
	if err := r.Register(cs); err != nil {
		t.Fatalf("Register list %s: %v", noun, err)
	}
}

func TestBuildCtx_ListAllowsParentId(t *testing.T) {
	// VerbList has AllowsParentId=true. An optional parent arg sets ctx.ParentId.
	r := New()
	registerWorkflowList(t, r, "listable", &spec.CommandSpec{})
	cs := r.GetSpec(VerbList, "listable")
	cmd := &cobra.Command{Use: cs.Command}
	r.bindWorkflowCmd(cmd, cs, func(*cmdctx.Ctx) error { return nil })
	cmd.Flags().Float64("timeout", 0, "timeout")

	ctx, err := buildCtx(cmd, cs, []string{"parent-123"}, r)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ctx.ParentId != "parent-123" {
		t.Fatalf("ctx.ParentId = %q, want %q", ctx.ParentId, "parent-123")
	}
}

func TestBuildCtx_ListNoParentIdOK(t *testing.T) {
	// VerbList with no args and no RequiresParentId should succeed with empty ParentId.
	r := New()
	registerWorkflowList(t, r, "listnoparent", &spec.CommandSpec{})
	cs := r.GetSpec(VerbList, "listnoparent")
	cmd := &cobra.Command{Use: cs.Command}
	r.bindWorkflowCmd(cmd, cs, func(*cmdctx.Ctx) error { return nil })
	cmd.Flags().Float64("timeout", 0, "timeout")

	ctx, err := buildCtx(cmd, cs, nil, r)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ctx.ParentId != "" {
		t.Fatalf("ctx.ParentId = %q, want empty", ctx.ParentId)
	}
}

func TestBuildCtx_ListRequiresParentId(t *testing.T) {
	// RequiresParentId=true with no args must error.
	r := New()
	registerWorkflowList(t, r, "listrequired", &spec.CommandSpec{
		RequiresParentId: true,
		ParentIdLabel:    "pipeline-id",
	})
	cs := r.GetSpec(VerbList, "listrequired")
	cmd := &cobra.Command{Use: cs.Command}
	r.bindWorkflowCmd(cmd, cs, func(*cmdctx.Ctx) error { return nil })
	cmd.Flags().Float64("timeout", 0, "timeout")

	_, err := buildCtx(cmd, cs, nil, r)
	if err == nil {
		t.Fatal("expected error for missing required parent id")
	}
	if !strings.Contains(err.Error(), "requires a positional") {
		t.Fatalf("error = %q, want %q", err, "requires a positional")
	}
}

func TestBuildCtx_ListTooManyArgs(t *testing.T) {
	// VerbGet/VerbList reject more than 1 positional arg.
	r := New()
	registerWorkflowList(t, r, "listargs", &spec.CommandSpec{})
	cs := r.GetSpec(VerbList, "listargs")
	cmd := &cobra.Command{Use: cs.Command}
	r.bindWorkflowCmd(cmd, cs, func(*cmdctx.Ctx) error { return nil })
	cmd.Flags().Float64("timeout", 0, "timeout")

	_, err := buildCtx(cmd, cs, []string{"p1", "p2"}, r)
	if err == nil {
		t.Fatal("expected error for extra argument")
	}
	if !strings.Contains(err.Error(), "unexpected argument") {
		t.Fatalf("error = %q, want %q", err, "unexpected argument")
	}
}

// ---- Create verb: AllowsId ----

func registerWorkflowCreate(t *testing.T, r *Registry, noun string, cs *spec.CommandSpec) {
	t.Helper()
	registerWorkflowNoun(t, r, noun)
	wfID := "test:create:" + noun
	r.RegisterWorkflow(wfID, func(*cmdctx.Ctx) error { return nil })
	cs.Command = "create " + noun
	cs.Verb = VerbCreate
	cs.VerbHandler = VerbCreate
	cs.Noun = noun
	cs.Module = "test"
	cs.HandlerType = spec.HandlerWorkflow
	cs.WorkflowID = wfID
	cs.NoAuth = true
	if err := r.Register(cs); err != nil {
		t.Fatalf("Register create %s: %v", noun, err)
	}
}

func TestBuildCtx_CreateAllowsIdOptional(t *testing.T) {
	// VerbCreate AllowsId=true; omitting the id is fine.
	r := New()
	registerWorkflowCreate(t, r, "created", &spec.CommandSpec{})
	cs := r.GetSpec(VerbCreate, "created")
	cmd := &cobra.Command{Use: cs.Command}
	r.bindWorkflowCmd(cmd, cs, func(*cmdctx.Ctx) error { return nil })
	cmd.Flags().Float64("timeout", 0, "timeout")

	ctx, err := buildCtx(cmd, cs, nil, r)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ctx.Id != "" {
		t.Fatalf("ctx.Id = %q, want empty", ctx.Id)
	}
}

func TestBuildCtx_CreateRequiresIdError(t *testing.T) {
	// VerbCreate + RequiresId=true: omitting id should error.
	r := New()
	registerWorkflowCreate(t, r, "reqcreate", &spec.CommandSpec{RequiresId: true})
	cs := r.GetSpec(VerbCreate, "reqcreate")
	cmd := &cobra.Command{Use: cs.Command}
	r.bindWorkflowCmd(cmd, cs, func(*cmdctx.Ctx) error { return nil })
	cmd.Flags().Float64("timeout", 0, "timeout")

	_, err := buildCtx(cmd, cs, nil, r)
	if err == nil {
		t.Fatal("expected error for missing required id")
	}
	if !strings.Contains(err.Error(), "requires a positional") {
		t.Fatalf("error = %q, want %q", err, "requires a positional")
	}
}

// ---- BuiltinFlags.Set and .Del ----

func TestBuildCtx_SetArgs(t *testing.T) {
	r := New()
	registerWorkflowExecute(t, r, "setargs", &spec.CommandSpec{
		BuiltinFlags: spec.BuiltinFlags{Set: true},
	})
	cs := r.GetSpec(VerbExecute, "setargs")
	cmd := buildWorkflowTestCmd(t, r, cs)
	if err := cmd.ParseFlags([]string{"--set", "key=value", "--set", "other=val2"}); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}
	ctx, err := buildCtx(cmd, cs, []string{"my-id"}, r)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ctx.SetArgs["key"] != "value" || ctx.SetArgs["other"] != "val2" {
		t.Fatalf("SetArgs = %v, unexpected", ctx.SetArgs)
	}
}

func TestBuildCtx_BareSetMember(t *testing.T) {
	r := New()
	for _, noun := range []spec.NounDef{
		{Noun: "widget", NounAliases: []string{"widgets"}, Fields: []spec.FieldDef{
			{ID: "modules", Expr: "it.modules", FieldType: "set", MutablePath: "modules"},
			{ID: "tags", Expr: "it.tags", FieldType: "tags", MutablePath: "tags"},
			{ID: "description", Expr: "it.description", MutablePath: "description"},
			{ID: "readonly", Expr: "it.readonly", FieldType: "set"},
		}},
		{Noun: "config", NounAliases: []string{"configs"}, Fields: []spec.FieldDef{
			{ID: "features", Expr: "it.features", FieldType: "set", MutablePath: "features"},
		}},
	} {
		if err := r.RegisterNoun(noun); err != nil {
			t.Fatal(err)
		}
	}

	tests := []struct {
		name, input, fieldsNoun, wantKey string
		positional                       bool
		noStrategy                       bool
		workflow                         bool
	}{
		{name: "update", input: "modules.CD", wantKey: "modules.CD"},
		{name: "no mutation strategy", input: "modules.CD", wantKey: "modules.CD", noStrategy: true},
		{name: "workflow", input: "modules.CD", wantKey: "modules.CD", workflow: true},
		{name: "legacy assignment", input: "modules.CD=", wantKey: "modules.CD"},
		{name: "positional", input: "modules.CD", wantKey: "modules.CD", positional: true},
		{name: "fields noun", input: "features.CI", fieldsNoun: "config", wantKey: "features.CI"},
		{name: "empty scalar value", input: "description=", wantKey: "description"},
		{name: "missing member", input: "modules", wantKey: "modules"},
		{name: "empty member", input: "modules.", wantKey: "modules."},
		{name: "scalar without value", input: "description"},
		{name: "map without value", input: "tags.env"},
		{name: "read-only set", input: "readonly.CD"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ep := &spec.EndpointSpec{UpdateStrategy: spec.UpdateStrategyGetThenPut}
			if tt.noStrategy {
				ep.UpdateStrategy = ""
			}
			cs := &spec.CommandSpec{Verb: VerbUpdate, Noun: "widget", FieldsNoun: tt.fieldsNoun,
				HandlerType: spec.HandlerEndpoint, Endpoint: ep,
				NoAuth: true, BuiltinFlags: spec.BuiltinFlags{Set: true}}
			cmd := &cobra.Command{Use: "widget"}
			if tt.workflow {
				cs.HandlerType, cs.Endpoint = spec.HandlerWorkflow, nil
				r.bindWorkflowCmd(cmd, cs, func(*cmdctx.Ctx) error { return nil })
			} else {
				r.bindEndpointCmdFlags(cmd, cs)
			}
			cmd.Flags().Float64("timeout", 0, "Command timeout in seconds")
			args := []string{"widget-id", "--set", tt.input}
			if tt.positional {
				args = []string{"widget-id", tt.input}
			}
			if err := cmd.ParseFlags(args); err != nil {
				t.Fatal(err)
			}
			ctx, err := buildCtx(cmd, cs, cmd.Flags().Args(), r)
			if tt.wantKey == "" {
				if err == nil || !strings.Contains(err.Error(), "key=value") {
					t.Fatalf("buildCtx() error = %v, want key=value error", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if value, ok := ctx.SetArgs[tt.wantKey]; !ok || value != "" {
				t.Fatalf("SetArgs = %v, want %q with empty value", ctx.SetArgs, tt.wantKey)
			}
		})
	}
}

func TestBuildCtx_SetArgsBadFormat(t *testing.T) {
	r := New()
	registerWorkflowExecute(t, r, "setbad", &spec.CommandSpec{
		BuiltinFlags: spec.BuiltinFlags{Set: true},
	})
	cs := r.GetSpec(VerbExecute, "setbad")
	cmd := buildWorkflowTestCmd(t, r, cs)
	if err := cmd.ParseFlags([]string{"--set", "noequals"}); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}
	_, err := buildCtx(cmd, cs, []string{"my-id"}, r)
	if err == nil {
		t.Fatal("expected error for bad key=value")
	}
	if !strings.Contains(err.Error(), "key=value") {
		t.Fatalf("error = %q, want key=value format hint", err)
	}
}

func TestBuildCtx_DelArgs(t *testing.T) {
	r := New()
	registerWorkflowExecute(t, r, "delargs", &spec.CommandSpec{
		BuiltinFlags: spec.BuiltinFlags{Del: true},
	})
	cs := r.GetSpec(VerbExecute, "delargs")
	cmd := buildWorkflowTestCmd(t, r, cs)
	if err := cmd.ParseFlags([]string{"--del", "field1", "--del", "field2"}); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}
	ctx, err := buildCtx(cmd, cs, []string{"my-id"}, r)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(ctx.DelArgs) != 2 || ctx.DelArgs[0] != "field1" {
		t.Fatalf("DelArgs = %v, unexpected", ctx.DelArgs)
	}
}

func TestBuildCtx_MutationFlagsPreserveRawOperands(t *testing.T) {
	for _, workflow := range []bool{false, true} {
		t.Run(fmt.Sprintf("workflow=%t", workflow), func(t *testing.T) {
			r := New()
			if err := r.RegisterNoun(spec.NounDef{Noun: "widget", Fields: []spec.FieldDef{
				{ID: "modules", Expr: "it.modules", MutablePath: "modules", FieldType: "set"},
			}}); err != nil {
				t.Fatal(err)
			}
			cs := &spec.CommandSpec{Command: "update widget", Verb: VerbUpdate, Noun: "widget",
				NoAuth: true, BuiltinFlags: spec.BuiltinFlags{Set: true}}
			cmd := &cobra.Command{Use: "widget"}
			if workflow {
				cs.HandlerType = spec.HandlerWorkflow
				r.bindWorkflowCmd(cmd, cs, func(*cmdctx.Ctx) error { return nil })
			} else {
				cs.HandlerType, cs.Endpoint = spec.HandlerEndpoint, &spec.EndpointSpec{}
				r.bindEndpointCmdFlags(cmd, cs)
			}
			cmd.Flags().Float64("timeout", 0, "Command timeout in seconds")
			if err := cmd.ParseFlags([]string{"id", "--set", "modules.CD", "--set=modules.CD=", "--set", "owner=user:a@x.com",
				"--del", "owners=", "--add=modules.CI", "--set", "name=a=b", "--del=modules.CD", "description=positional"}); err != nil {
				t.Fatal(err)
			}
			ctx, err := buildCtx(cmd, cs, cmd.Flags().Args(), r)
			if err != nil {
				t.Fatal(err)
			}
			want := []cmdctx.FieldMutation{
				{Kind: cmdctx.MutationSet, Raw: "modules.CD", Key: "modules.CD"},
				{Kind: cmdctx.MutationSet, Raw: "modules.CD=", Key: "modules.CD", HasValue: true},
				{Kind: cmdctx.MutationSet, Raw: "owner=user:a@x.com", Key: "owner", Value: "user:a@x.com", HasValue: true},
				{Kind: cmdctx.MutationDelete, Raw: "owners=", Key: "owners", HasValue: true},
				{Kind: cmdctx.MutationAdd, Raw: "modules.CI", Key: "modules.CI"},
				{Kind: cmdctx.MutationSet, Raw: "name=a=b", Key: "name", Value: "a=b", HasValue: true},
				{Kind: cmdctx.MutationDelete, Raw: "modules.CD", Key: "modules.CD"},
				{Kind: cmdctx.MutationSet, Raw: "description=positional", Key: "description", Value: "positional", HasValue: true},
			}
			if !reflect.DeepEqual(ctx.MutationFlags, want) {
				t.Fatalf("MutationFlags = %#v, want %#v", ctx.MutationFlags, want)
			}
			if ctx.SetArgs["modules.CD"] != "" || ctx.SetArgs["description"] != "positional" || len(ctx.DelArgs) != 2 {
				t.Fatalf("legacy args changed: SetArgs=%v DelArgs=%v", ctx.SetArgs, ctx.DelArgs)
			}
		})
	}
}

// ---- HasArgs ----

func TestBuildCtx_HasArgs(t *testing.T) {
	// HasArgs=true: extra positional args beyond the id go into ctx.Args.
	r := New()
	registerWorkflowExecute(t, r, "hasargs", &spec.CommandSpec{HasArgs: true})
	cs := r.GetSpec(VerbExecute, "hasargs")
	cmd := buildWorkflowTestCmd(t, r, cs)
	ctx, err := buildCtx(cmd, cs, []string{"my-id", "extra1", "extra2"}, r)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(ctx.Args) != 2 || ctx.Args[0] != "extra1" {
		t.Fatalf("ctx.Args = %v, want [extra1 extra2]", ctx.Args)
	}
}

// ---- MultiLevel + --level flag ----

func TestBuildCtx_MultiLevel_LevelFlagValid(t *testing.T) {
	r := New()
	if err := r.RegisterNoun(spec.NounDef{Noun: "mlres", MultiLevel: true}); err != nil {
		t.Fatalf("RegisterNoun: %v", err)
	}
	wfID := "test:execute:mlres"
	r.RegisterWorkflow(wfID, func(*cmdctx.Ctx) error { return nil })
	cs := &spec.CommandSpec{
		Command: "execute mlres", Verb: VerbExecute, VerbHandler: VerbExecute,
		Noun: "mlres", Module: "test", HandlerType: spec.HandlerWorkflow,
		WorkflowID: wfID, NoAuth: true,
	}
	if err := r.Register(cs); err != nil {
		t.Fatalf("Register: %v", err)
	}
	cs = r.GetSpec(VerbExecute, "mlres")

	cmd := &cobra.Command{Use: cs.Command}
	r.bindWorkflowCmd(cmd, cs, func(*cmdctx.Ctx) error { return nil })
	cmd.Flags().Float64("timeout", 0, "timeout")
	if err := cmd.ParseFlags([]string{"--level", "org"}); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}
	ctx, err := buildCtx(cmd, cs, []string{"my-id"}, r)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ctx.Level != "org" {
		t.Fatalf("ctx.Level = %q, want %q", ctx.Level, "org")
	}
}

func TestBuildCtx_MultiLevel_LevelFlagInvalid(t *testing.T) {
	r := New()
	if err := r.RegisterNoun(spec.NounDef{Noun: "mlres2", MultiLevel: true}); err != nil {
		t.Fatalf("RegisterNoun: %v", err)
	}
	wfID := "test:execute:mlres2"
	r.RegisterWorkflow(wfID, func(*cmdctx.Ctx) error { return nil })
	cs := &spec.CommandSpec{
		Command: "execute mlres2", Verb: VerbExecute, VerbHandler: VerbExecute,
		Noun: "mlres2", Module: "test", HandlerType: spec.HandlerWorkflow,
		WorkflowID: wfID, NoAuth: true,
	}
	if err := r.Register(cs); err != nil {
		t.Fatalf("Register: %v", err)
	}
	cs = r.GetSpec(VerbExecute, "mlres2")

	cmd := &cobra.Command{Use: cs.Command}
	r.bindWorkflowCmd(cmd, cs, func(*cmdctx.Ctx) error { return nil })
	cmd.Flags().Float64("timeout", 0, "timeout")
	if err := cmd.ParseFlags([]string{"--level", "galaxy"}); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}
	_, err := buildCtx(cmd, cs, []string{"my-id"}, r)
	if err == nil {
		t.Fatal("expected error for invalid --level")
	}
	if !strings.Contains(err.Error(), "invalid --level") {
		t.Fatalf("error = %q, want invalid --level", err)
	}
}

func TestBuildCtx_MultiLevel_PrefixConflictsWithLevelFlag(t *testing.T) {
	// id with "org." prefix + --level account should conflict.
	r := New()
	if err := r.RegisterNoun(spec.NounDef{Noun: "mlres3", MultiLevel: true}); err != nil {
		t.Fatalf("RegisterNoun: %v", err)
	}
	wfID := "test:execute:mlres3"
	r.RegisterWorkflow(wfID, func(*cmdctx.Ctx) error { return nil })
	cs := &spec.CommandSpec{
		Command: "execute mlres3", Verb: VerbExecute, VerbHandler: VerbExecute,
		Noun: "mlres3", Module: "test", HandlerType: spec.HandlerWorkflow,
		WorkflowID: wfID, NoAuth: true,
	}
	if err := r.Register(cs); err != nil {
		t.Fatalf("Register: %v", err)
	}
	cs = r.GetSpec(VerbExecute, "mlres3")

	cmd := &cobra.Command{Use: cs.Command}
	r.bindWorkflowCmd(cmd, cs, func(*cmdctx.Ctx) error { return nil })
	cmd.Flags().Float64("timeout", 0, "timeout")
	if err := cmd.ParseFlags([]string{"--level", "account"}); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}
	// "org.myid" sets level=org from prefix; --level=account conflicts.
	_, err := buildCtx(cmd, cs, []string{"org.myid"}, r)
	if err == nil {
		t.Fatal("expected conflict error")
	}
	if !strings.Contains(err.Error(), "conflicts with") {
		t.Fatalf("error = %q, want conflicts with", err)
	}
}

// ---- resolveFlagValues ----

func TestBuildCtx_ResolveFlagValues_FnNotRegistered(t *testing.T) {
	r := New()
	registerWorkflowExecute(t, r, "resolvefn", &spec.CommandSpec{
		Flags: []spec.Flag{
			{Name: "myarg", FlagResolveFn: "unregistered_fn", Description: "test"},
		},
	})
	cs := r.GetSpec(VerbExecute, "resolvefn")
	cmd := buildWorkflowTestCmd(t, r, cs)
	if err := cmd.ParseFlags([]string{"--myarg", "somevalue"}); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}
	_, err := buildCtx(cmd, cs, []string{"my-id"}, r)
	if err == nil {
		t.Fatal("expected error for unregistered flag_resolve_fn")
	}
	if !strings.Contains(err.Error(), "not registered") {
		t.Fatalf("error = %q, want 'not registered'", err)
	}
}

func TestBuildCtx_ResolveFlagValues_FnReturnsError(t *testing.T) {
	r := New()
	r.RegisterFlagResolveFn("fail_fn", func(_ *cmdctx.Ctx, raw string) (*cmdctx.FlagResolveResult, error) {
		return nil, fmt.Errorf("resolve failed: %s", raw)
	})
	registerWorkflowExecute(t, r, "resolveerr", &spec.CommandSpec{
		Flags: []spec.Flag{
			{Name: "myarg", FlagResolveFn: "fail_fn", Description: "test"},
		},
	})
	cs := r.GetSpec(VerbExecute, "resolveerr")
	cmd := buildWorkflowTestCmd(t, r, cs)
	if err := cmd.ParseFlags([]string{"--myarg", "somevalue"}); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}
	_, err := buildCtx(cmd, cs, []string{"my-id"}, r)
	if err == nil {
		t.Fatal("expected error from flag resolve fn")
	}
	if !strings.Contains(err.Error(), "resolve failed") {
		t.Fatalf("error = %q, want 'resolve failed'", err)
	}
}

func TestBuildCtx_ResolveFlagValues_FnTransforms(t *testing.T) {
	r := New()
	r.RegisterFlagResolveFn("upper_fn", func(_ *cmdctx.Ctx, raw string) (*cmdctx.FlagResolveResult, error) {
		return &cmdctx.FlagResolveResult{Value: strings.ToUpper(raw)}, nil
	})
	registerWorkflowExecute(t, r, "resolveok", &spec.CommandSpec{
		Flags: []spec.Flag{
			{Name: "myarg", FlagResolveFn: "upper_fn", Description: "test"},
		},
	})
	cs := r.GetSpec(VerbExecute, "resolveok")
	cmd := buildWorkflowTestCmd(t, r, cs)
	if err := cmd.ParseFlags([]string{"--myarg", "hello"}); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}
	ctx, err := buildCtx(cmd, cs, []string{"my-id"}, r)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cmdctx.GetString(ctx.FlagValues, "myarg") != "HELLO" {
		t.Fatalf("FlagValues[myarg] = %q, want %q", cmdctx.GetString(ctx.FlagValues, "myarg"), "HELLO")
	}
}

// ---- buildDetailCtx ----

func TestBuildDetailCtx(t *testing.T) {
	r := New()
	registerWorkflowExecute(t, r, "detailnoun", &spec.CommandSpec{})
	cs := r.GetSpec(VerbExecute, "detailnoun")
	cmd := buildWorkflowTestCmd(t, r, cs)
	parent, err := buildCtx(cmd, cs, []string{"parent-id"}, r)
	if err != nil {
		t.Fatalf("setup buildCtx: %v", err)
	}
	parent.Level = "org"
	parent.UIHistory = []cmdctx.UILink{{Verb: VerbGet, Noun: "detailnoun", Id: "grandparent-id"}}

	detailCS := &spec.CommandSpec{
		Verb: VerbGet, VerbHandler: VerbGet, Noun: "detailnoun", Flags: []spec.Flag{{Name: "filter"}},
	}
	detail, err := buildDetailCtx(parent, detailCS, "child-id")
	if err != nil {
		t.Fatalf("buildDetailCtx: %v", err)
	}

	if detail.Id != "child-id" {
		t.Fatalf("detail.Id = %q, want %q", detail.Id, "child-id")
	}
	if detail.Level != "org" {
		t.Fatalf("detail.Level = %q, want %q", detail.Level, "org")
	}
	if detail.Verb != VerbGet {
		t.Fatalf("detail.Verb = %q, want %q", detail.Verb, VerbGet)
	}
	if detail.FormatFlags.Format != "text" {
		t.Fatalf("detail.FormatFlags.Format = %q, want %q", detail.FormatFlags.Format, "text")
	}
	if detail.Context == nil {
		t.Fatal("detail.Context is nil")
	}
	if provided, exists := detail.ProvidedFlags["filter"]; !exists || provided {
		t.Fatalf("detail filter presence = (%t, %t), want (false, true)", provided, exists)
	}
	if len(detail.UIHistory) != 1 || detail.UIHistory[0].Id != "grandparent-id" {
		t.Fatalf("detail.UIHistory = %+v, want parent's UIHistory carried forward", detail.UIHistory)
	}
}

func TestDerivedContextsPreserveSensitiveHTTP(t *testing.T) {
	for _, tc := range []struct{ parent, target bool }{{false, false}, {true, false}, {false, true}, {true, true}} {
		t.Run(fmt.Sprintf("parent=%t,target=%t", tc.parent, tc.target), func(t *testing.T) {
			parent := &cmdctx.Ctx{Context: context.Background(), SensitiveHTTP: tc.parent}
			cs := &spec.CommandSpec{NoAuth: true, SensitiveHTTP: tc.target}
			want := tc.parent || tc.target
			detail, err := buildDetailCtx(parent, cs, "id")
			if err != nil {
				t.Fatalf("build detail context: %v", err)
			}
			if got := detail.SensitiveHTTP; got != want {
				t.Errorf("detail sensitive = %t, want %t", got, want)
			}
			if got := buildPickerCtx(parent, cs).SensitiveHTTP; got != want {
				t.Errorf("picker sensitive = %t, want %t", got, want)
			}
			link, err := buildLinkCtx(parent, &cmdctx.UILink{}, cs)
			if err != nil {
				t.Fatalf("build link context: %v", err)
			}
			if got := link.SensitiveHTTP; got != want {
				t.Errorf("link sensitive = %t, want %t", got, want)
			}
		})
	}
}

func TestBuildPickerCtx_SeedsUnprovidedSearch(t *testing.T) {
	parent := &cmdctx.Ctx{}
	listCs := &spec.CommandSpec{Verb: VerbList, Noun: "thing", Flags: []spec.Flag{{Name: "search"}, {Name: "status"}}}
	picker := buildPickerCtx(parent, listCs)
	if value, exists := picker.FlagValues["search"]; !exists || value != "" {
		t.Fatalf("picker search = (%v, %t), want (empty string, true)", value, exists)
	}
	if provided, exists := picker.ProvidedFlags["search"]; !exists || provided {
		t.Fatalf("picker search presence = (%t, %t), want (false, true)", provided, exists)
	}
	if provided, exists := picker.ProvidedFlags["status"]; !exists || provided {
		t.Fatalf("picker status presence = (%t, %t), want (false, true)", provided, exists)
	}
	picker.SetFlag("search", "term")
	if !picker.ProvidedFlags["search"] || picker.FlagValues["search"] != "term" {
		t.Fatalf("picker search = (%v, %t), want (term, true)", picker.FlagValues["search"], picker.ProvidedFlags["search"])
	}
}

// ---- validateIdParts via AllowsParentId ----

func TestValidateIdParts_ParentIdSlashNotAllowed(t *testing.T) {
	r := New()
	registerWorkflowList(t, r, "parentslash", &spec.CommandSpec{})
	cs := r.GetSpec(VerbList, "parentslash")
	cmd := &cobra.Command{Use: cs.Command}
	r.bindWorkflowCmd(cmd, cs, func(*cmdctx.Ctx) error { return nil })
	cmd.Flags().Float64("timeout", 0, "timeout")

	_, err := buildCtx(cmd, cs, []string{"parent/bad"}, r)
	if err == nil {
		t.Fatal("expected error for slash in parent id")
	}
	if !strings.Contains(err.Error(), "must not contain '/'") {
		t.Fatalf("error = %q, want must not contain '/'", err)
	}
}

func TestValidateIdParts_IdPartsPopulated(t *testing.T) {
	// IdParts=2 and exactly 2 slash-separated parts: IdParts slice should be populated.
	r := New()
	registerWorkflowExecute(t, r, "twoparts", &spec.CommandSpec{
		IdParts: 2,
		IdLabel: "<a/b>",
	})
	cs := r.GetSpec(VerbExecute, "twoparts")
	cmd := buildWorkflowTestCmd(t, r, cs)
	ctx, err := buildCtx(cmd, cs, []string{"agentA/clusterB"}, r)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(ctx.IdParts) != 2 || ctx.IdParts[0] != "agentA" || ctx.IdParts[1] != "clusterB" {
		t.Fatalf("ctx.IdParts = %v, want [agentA clusterB]", ctx.IdParts)
	}
}

func TestBuildCtx_LegacyIdTakesLeadingBracketLiterally(t *testing.T) {
	r := New()
	registerWorkflowExecute(t, r, "legacytwo", &spec.CommandSpec{IdParts: 2})
	cs := r.GetSpec(VerbExecute, "legacytwo")
	ctx, err := buildCtx(buildWorkflowTestCmd(t, r, cs), cs, []string{`["a/b"]`}, r)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if want := []string{`["a`, `b"]`}; !reflect.DeepEqual(ctx.IdParts, want) || ctx.Ids != nil {
		t.Fatalf("IdParts = %q, Ids = %v; want %q and nil Ids", ctx.IdParts, ctx.Ids, want)
	}
}

func TestBuildCtx_IdFormats(t *testing.T) {
	r := New()
	registerWorkflowExecute(t, r, "artifact", &spec.CommandSpec{IdFormats: []string{"<registry>/<name...>/<version>"}})
	registerWorkflowList(t, r, "execution", &spec.CommandSpec{IdFormats: []string{"<pipeline>/<stage>", "<pipeline>"}})
	exec, list := r.GetSpec(VerbExecute, "artifact"), r.GetSpec(VerbList, "execution")

	ctx, err := buildCtx(buildWorkflowTestCmd(t, r, exec), exec, []string{"reg/@scope/pkg/1.0"}, r)
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if want := map[string]string{"registry": "reg", "name": "@scope/pkg", "version": "1.0"}; !reflect.DeepEqual(ctx.Ids, want) {
		t.Fatalf("Ids = %v, want %v", ctx.Ids, want)
	}
	if ctx.IdHint == "" {
		t.Fatal("IdHint empty, want hint for a multi-segment <name...>")
	}
	if _, err := buildCtx(buildWorkflowTestCmd(t, r, exec), exec, []string{"reg/pkg"}, r); err == nil ||
		!strings.Contains(err.Error(), "<registry>/<name...>/<version>") {
		t.Fatalf("no-match err = %v, want accepted formats listed", err)
	}

	cmd := &cobra.Command{Use: list.Command}
	r.bindWorkflowCmd(cmd, list, func(*cmdctx.Ctx) error { return nil })
	cmd.Flags().Float64("timeout", 0, "timeout")
	ctx, err = buildCtx(cmd, list, []string{`["p/1"]`}, r)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	env := exprenv.Make(ctx)
	if got := exprenv.EvalExpr(env, `ctx.ids.pipeline + "|" + ctx.ids.stage + "|" + ctx.parentIdParts[0]`); got != "p/1||p/1" {
		t.Fatalf("list scope env = %q, want %q", got, "p/1||p/1")
	}
}

func TestBuildUseString_IdFormats(t *testing.T) {
	cs := &spec.CommandSpec{Verb: VerbGet, Noun: "execution", IdFormats: []string{"<pipeline>/<execution>", "<execution>"}}
	if got, want := buildUseString(cs, verbRegistry[VerbGet]), "execution <pipeline>/<execution> | <execution>"; got != want {
		t.Fatalf("Use = %q, want %q", got, want)
	}
	cs.IdLabel = "<execution_id>"
	if got, want := buildUseString(cs, verbRegistry[VerbGet]), "execution <execution_id>"; got != want {
		t.Fatalf("Use with id_label = %q, want %q", got, want)
	}
}

func TestWithIdHint(t *testing.T) {
	hinted := &cmdctx.Ctx{IdHint: "hint: x"}
	tests := []struct {
		name string
		ctx  *cmdctx.Ctx
		err  error
		want string
	}{
		{"4xx gets hint", hinted, &client.APIError{Status: 404, Msg: "not found"}, "API error 404: not found\nhint: x"},
		{"5xx unchanged", hinted, &client.APIError{Status: 500, Msg: "boom"}, "API error 500: boom"},
		{"non-API unchanged", hinted, fmt.Errorf("other"), "other"},
		{"no hint unchanged", &cmdctx.Ctx{}, &client.APIError{Status: 404, Msg: "not found"}, "API error 404: not found"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := withIdHint(tt.ctx, tt.err); got.Error() != tt.want {
				t.Fatalf("withIdHint = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestBuildDetailCtx_IdFormats(t *testing.T) {
	r := New()
	registerWorkflowExecute(t, r, "fmtdetail", &spec.CommandSpec{})
	cs := r.GetSpec(VerbExecute, "fmtdetail")
	parent, err := buildCtx(buildWorkflowTestCmd(t, r, cs), cs, []string{"parent-id"}, r)
	if err != nil {
		t.Fatalf("setup buildCtx: %v", err)
	}
	detailCS := &spec.CommandSpec{Verb: VerbGet, VerbHandler: VerbGet, Noun: "fmtdetail",
		IdFormats: []string{"<registry>/<name...>/<version>"}}

	detail, err := buildDetailCtx(parent, detailCS, "reg/a/b/v1")
	if err != nil {
		t.Fatalf("buildDetailCtx: %v", err)
	}
	if want := map[string]string{"registry": "reg", "name": "a/b", "version": "v1"}; !reflect.DeepEqual(detail.Ids, want) {
		t.Fatalf("Ids = %v, want %v", detail.Ids, want)
	}
	if want := []string{"reg", "a/b", "v1"}; !reflect.DeepEqual(detail.IdParts, want) {
		t.Fatalf("IdParts = %v, want %v", detail.IdParts, want)
	}
	if _, err := buildDetailCtx(parent, detailCS, "reg"); err == nil {
		t.Fatal("id matching no format: want error")
	}
}

func TestBuildCtx_IdFormatsUIPartialPrefix(t *testing.T) {
	r := New()
	registerWorkflowNoun(t, r, "uiartifact")
	r.RegisterWorkflow("test:get:uiartifact", func(*cmdctx.Ctx) error { return nil })
	cs := &spec.CommandSpec{Command: "get uiartifact", Verb: VerbGet, VerbHandler: VerbGet, Noun: "uiartifact", Module: "test",
		HandlerType: spec.HandlerWorkflow, WorkflowID: "test:get:uiartifact", NoAuth: true,
		IdFormats:     []string{"<registry>/<name...>/<version>"},
		CompletionSeq: []spec.CompletionSeqStep{{CompletionNoun: "a"}, {CompletionNoun: "b"}, {CompletionNoun: "c"}}}
	if err := r.Register(cs); err != nil {
		t.Fatal(err)
	}
	cmd := buildWorkflowTestCmd(t, r, cs)
	if _, err := buildCtx(cmd, cs, []string{"reg/"}, r); err == nil {
		t.Fatal("partial id without --ui: want format mismatch error")
	}
	if cmd.Flags().Lookup("ui") == nil {
		cmd.Flags().Bool("ui", false, "ui")
	}
	if err := cmd.ParseFlags([]string{"--ui"}); err != nil {
		t.Fatal(err)
	}
	ctx, err := buildCtx(cmd, cs, []string{"reg/"}, r)
	if err != nil {
		t.Fatalf("partial id with --ui: %v", err)
	}
	if ctx.Id != "reg/" || ctx.Ids != nil {
		t.Fatalf("Id = %q, Ids = %v; want unparsed %q", ctx.Id, ctx.Ids, "reg/")
	}
	if err := ensureIds(cs, ctx); err == nil {
		t.Fatal("ensureIds on a partial id the picker did not complete: want format mismatch error")
	}
	ctx, err = buildCtx(cmd, cs, []string{"reg/a/b/v1"}, r)
	if err != nil {
		t.Fatal(err)
	}
	if err := ensureIds(cs, ctx); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"registry": "reg", "name": "a/b", "version": "v1"}
	if !reflect.DeepEqual(ctx.Ids, want) {
		t.Fatalf("Ids = %v, want %v", ctx.Ids, want)
	}
}

func TestExprEnv_IdJoinUsesNounGetFormats(t *testing.T) {
	r := New()
	registerWorkflowNoun(t, r, "branch")
	registerWorkflowNoun(t, r, "listing")
	wf := func(*cmdctx.Ctx) error { return nil }
	r.RegisterWorkflow("test:get:branch", wf)
	if err := r.Register(&spec.CommandSpec{Command: "get branch", Verb: VerbGet, VerbHandler: VerbGet, Noun: "branch", Module: "test",
		HandlerType: spec.HandlerWorkflow, WorkflowID: "test:get:branch", NoAuth: true, IdFormats: []string{"<repo>/<branch...>"}}); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		ctx  *cmdctx.Ctx
		want string
	}{
		{"noun get formats", &cmdctx.Ctx{Noun: "branch", Resolver: r}, `r/feature/x|["r/x","main"]|r/7`},
		{"fields_noun get formats", &cmdctx.Ctx{Noun: "listing", FieldsNoun: "branch", Resolver: r}, `r/feature/x|["r/x","main"]|r/7`},
		{"no formats", &cmdctx.Ctx{Noun: "listing", Resolver: r}, `["r","feature/x"]|["r/x","main"]|r/7`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := exprenv.Make(tt.ctx)
			got := exprenv.EvalExpr(env, `idjoin("r", "feature/x") + "|" + idjoin("r/x", "main") + "|" + idjoin("r", 7)`)
			if got != tt.want {
				t.Fatalf("idjoin = %q, want %q", got, tt.want)
			}
		})
	}
}
