// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package registry

import (
	"strings"
	"testing"

	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/spec"
)

// ---------------------------------------------------------------------------
// checkFunctionsSpec — all fn-reference branches
// ---------------------------------------------------------------------------

func TestCheckFunctions_TextFormatterMissing(t *testing.T) {
	r := New()
	r.RegisterNoun(spec.NounDef{Noun: "thing"})
	r.specs[VerbGet] = append(r.specs[VerbGet], &spec.CommandSpec{
		Command:     "get thing",
		Verb:        VerbGet,
		Noun:        "thing",
		Module:      "test",
		HandlerType: spec.HandlerEndpoint,
		Endpoint: &spec.EndpointSpec{
			Method:        "GET",
			TextFormatter: "missing_formatter",
			ItemExpr:      "it",
		},
	})
	err := r.CheckFunctions()
	if err == nil {
		t.Fatal("expected error for missing text_formatter")
	}
	if !strings.Contains(err.Error(), "text_formatter") {
		t.Fatalf("error = %q, want text_formatter mention", err)
	}
}

func TestCheckUICommands_BReserved(t *testing.T) {
	r := New()
	r.specs[VerbGet] = append(r.specs[VerbGet], &spec.CommandSpec{
		Command: "get thing",
		Verb:    VerbGet,
		Noun:    "thing",
		Module:  "test",
	})
	if err := r.RegisterNoun(spec.NounDef{
		Noun: "thing",
		UICommands: []spec.UICommand{
			{Key: "b", UICommandType: spec.UICommandText, Default: true, Noun: "thing"},
		},
	}); err != nil {
		t.Fatalf("RegisterNoun: %v", err)
	}
	err := r.CheckFunctions()
	if err == nil {
		t.Fatal(`expected error for reserved key "b"`)
	}
	if !strings.Contains(err.Error(), `key "b" is reserved`) {
		t.Fatalf("error = %q, want reserved key mention", err)
	}
}

func TestCheckUICommands_PromptInputFlag(t *testing.T) {
	cases := []struct {
		name    string
		verb    string
		flag    string
		noEp    bool
		wf      bool
		multi   bool
		array   bool
		wantErr string
	}{
		{"ok", VerbExecute, "comment", false, false, false, false, ""},
		{"non-endpoint target", VerbExecute, "comment", true, false, false, false, "not an endpoint command"},
		{"workflow with endpoint metadata", VerbExecute, "comment", false, true, false, false, "needs the terminal"},
		{"undeclared flag", VerbExecute, "message", false, false, false, false, `input_flag "message" is not a flag`},
		{"multi input flag", VerbExecute, "comment", false, false, true, false, "single-value flag"},
		{"array input flag", VerbExecute, "comment", false, false, false, true, "single-value flag"},
		{"read verb", VerbGet, "comment", false, false, false, false, "verb must be"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := New()
			r.specs[VerbGet] = append(r.specs[VerbGet], &spec.CommandSpec{Command: "get thing", Verb: VerbGet, Noun: "thing", Module: "test"})
			target := &spec.CommandSpec{
				Command: "execute thing:approve", Verb: VerbExecute, Noun: "thing:approve", Module: "test",
				Flags: []spec.Flag{{Name: "comment"}},
			}
			if !tc.noEp {
				target.Endpoint = &spec.EndpointSpec{}
			}
			target.Flags[0].IsMulti, target.Flags[0].IsArray = tc.multi, tc.array
			if tc.wf {
				target.HandlerType = spec.HandlerWorkflow
			}
			r.specs[VerbExecute] = append(r.specs[VerbExecute], target)
			if err := r.RegisterNoun(spec.NounDef{
				Noun: "thing",
				UICommands: []spec.UICommand{
					{Key: "d", UICommandType: spec.UICommandText, Default: true, Noun: "thing"},
					{Key: "a", UICommandType: spec.UICommandPrompt, Verb: tc.verb, Noun: "thing:approve", InputFlag: tc.flag},
				},
			}); err != nil {
				t.Fatalf("RegisterNoun: %v", err)
			}
			err := r.CheckFunctions()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

func TestCheckFunctions_BodyFnMissing(t *testing.T) {
	r := New()
	r.RegisterNoun(spec.NounDef{Noun: "thing2"})
	r.specs[VerbCreate] = append(r.specs[VerbCreate], &spec.CommandSpec{
		Command:     "create thing2",
		Verb:        VerbCreate,
		Noun:        "thing2",
		Module:      "test",
		HandlerType: spec.HandlerEndpoint,
		Endpoint: &spec.EndpointSpec{
			Method: "POST",
			BodyFn: "missing_body_fn",
		},
	})
	err := r.CheckFunctions()
	if err == nil {
		t.Fatal("expected error for missing body_fn")
	}
	if !strings.Contains(err.Error(), "body_fn") {
		t.Fatalf("error = %q, want body_fn mention", err)
	}
}

func TestCheckFunctions_QueryParamsFnMissing(t *testing.T) {
	r := New()
	r.RegisterNoun(spec.NounDef{Noun: "thing3"})
	r.specs[VerbList] = append(r.specs[VerbList], &spec.CommandSpec{
		Command:     "list thing3",
		Verb:        VerbList,
		Noun:        "thing3",
		Module:      "test",
		HandlerType: spec.HandlerEndpoint,
		Endpoint: &spec.EndpointSpec{
			Method:        "GET",
			ItemsExpr:     "it",
			QueryParamsFn: "missing_qp_fn",
		},
	})
	err := r.CheckFunctions()
	if err == nil {
		t.Fatal("expected error for missing query_params_fn")
	}
	if !strings.Contains(err.Error(), "query_params_fn") {
		t.Fatalf("error = %q, want query_params_fn mention", err)
	}
}

func TestCheckFunctions_FollowFnMissing(t *testing.T) {
	r := New()
	r.RegisterNoun(spec.NounDef{Noun: "thing4"})
	r.specs[VerbExecute] = append(r.specs[VerbExecute], &spec.CommandSpec{
		Command:     "execute thing4",
		Verb:        VerbExecute,
		Noun:        "thing4",
		Module:      "test",
		HandlerType: spec.HandlerWorkflow,
		WorkflowID:  "test:noop_follow",
		FollowFn:    "missing_follow_fn",
	})
	r.RegisterWorkflow("test:noop_follow", func(*cmdctx.Ctx) error { return nil })
	err := r.CheckFunctions()
	if err == nil {
		t.Fatal("expected error for missing follow_fn")
	}
	if !strings.Contains(err.Error(), "follow_fn") {
		t.Fatalf("error = %q, want follow_fn mention", err)
	}
}

func TestCheckFunctions_FlagCompletionFnMissing(t *testing.T) {
	r := New()
	wfID := "test:noop_completion"
	r.RegisterWorkflow(wfID, func(*cmdctx.Ctx) error { return nil })
	r.specs[VerbExecute] = append(r.specs[VerbExecute], &spec.CommandSpec{
		Command:     "execute thing5",
		Verb:        VerbExecute,
		Noun:        "thing5",
		Module:      "test",
		HandlerType: spec.HandlerWorkflow,
		WorkflowID:  wfID,
		Flags: []spec.Flag{
			{Name: "env", CompletionFn: "missing_completion_fn"},
		},
	})
	err := r.CheckFunctions()
	if err == nil {
		t.Fatal("expected error for missing completion_fn")
	}
	if !strings.Contains(err.Error(), "completion_fn") {
		t.Fatalf("error = %q, want completion_fn mention", err)
	}
}

func TestCheckFunctions_FlagResolveFnMissing(t *testing.T) {
	r := New()
	wfID := "test:noop_resolvefn"
	r.RegisterWorkflow(wfID, func(*cmdctx.Ctx) error { return nil })
	r.specs[VerbExecute] = append(r.specs[VerbExecute], &spec.CommandSpec{
		Command:     "execute thing6",
		Verb:        VerbExecute,
		Noun:        "thing6",
		Module:      "test",
		HandlerType: spec.HandlerWorkflow,
		WorkflowID:  wfID,
		Flags: []spec.Flag{
			{Name: "myarg", FlagResolveFn: "missing_resolve_fn"},
		},
	})
	err := r.CheckFunctions()
	if err == nil {
		t.Fatal("expected error for missing flag_resolve_fn")
	}
	if !strings.Contains(err.Error(), "flag_resolve_fn") {
		t.Fatalf("error = %q, want flag_resolve_fn mention", err)
	}
}

func TestCheckFunctions_InitErrsIncluded(t *testing.T) {
	r := New()
	r.initErrs = append(r.initErrs, "synthetic init error")
	err := r.CheckFunctions()
	if err == nil {
		t.Fatal("expected error from initErrs")
	}
	if !strings.Contains(err.Error(), "synthetic init error") {
		t.Fatalf("error = %q, want init error text", err)
	}
}

// ---------------------------------------------------------------------------
// CheckWarnings
// ---------------------------------------------------------------------------

func TestCheckWarnings_ListMissingPaging(t *testing.T) {
	r := New()
	r.RegisterNoun(spec.NounDef{Noun: "nopaging"})
	r.specs[VerbList] = append(r.specs[VerbList], &spec.CommandSpec{
		Command:     "list nopaging",
		Verb:        VerbList,
		VerbHandler: VerbList,
		Noun:        "nopaging",
		Module:      "test",
		HandlerType: spec.HandlerEndpoint,
		Endpoint:    &spec.EndpointSpec{Method: "GET", ItemsExpr: "it"},
	})
	warns := r.CheckWarnings()
	found := false
	for _, w := range warns {
		if strings.Contains(w, "paging_strategy") {
			found = true
		}
	}
	if !found {
		t.Fatalf("CheckWarnings() = %v, want paging_strategy warning", warns)
	}
}

func TestCheckWarnings_ListMissingGetIdExpr(t *testing.T) {
	r := New()
	r.RegisterNoun(spec.NounDef{Noun: "nogetid"})
	r.specs[VerbList] = append(r.specs[VerbList], &spec.CommandSpec{
		Command:     "list nogetid",
		Verb:        VerbList,
		VerbHandler: VerbList,
		Noun:        "nogetid",
		Module:      "test",
		HandlerType: spec.HandlerEndpoint,
		Endpoint: &spec.EndpointSpec{
			Method:    "GET",
			ItemsExpr: "it",
			Paging:    &spec.PagingSpec{PagingStrategy: spec.PagingStrategyFlatList},
		},
	})
	warns := r.CheckWarnings()
	found := false
	for _, w := range warns {
		if strings.Contains(w, "get_id_expr") {
			found = true
		}
	}
	if !found {
		t.Fatalf("CheckWarnings() = %v, want get_id_expr warning", warns)
	}
}

func TestCheckWarnings_ModuleMissingHelpText(t *testing.T) {
	r := New()
	r.SetModuleMeta(spec.ModuleMeta{Name: "mymod"}) // no HelpText
	warns := r.CheckWarnings()
	found := false
	for _, w := range warns {
		if strings.Contains(w, "missing help_text") {
			found = true
		}
	}
	if !found {
		t.Fatalf("CheckWarnings() = %v, want missing help_text warning", warns)
	}
}

func TestCheckWarnings_SkipsDevOnly(t *testing.T) {
	r := New()
	r.specs[VerbList] = append(r.specs[VerbList], &spec.CommandSpec{
		Command:     "list devonly",
		Verb:        VerbList,
		VerbHandler: VerbList,
		Noun:        "devonly",
		Module:      "test",
		HandlerType: spec.HandlerEndpoint,
		DevOnly:     true,
		Endpoint:    &spec.EndpointSpec{Method: "GET", ItemsExpr: "it"},
	})
	warns := r.CheckWarnings()
	for _, w := range warns {
		if strings.Contains(w, "devonly") {
			t.Fatalf("CheckWarnings() should skip DevOnly, got: %v", w)
		}
	}
}

// ---------------------------------------------------------------------------
// validateSpec / validateVerbNounShape / validateConfirmMode / validateEndpointConstraints / validatePaging
// ---------------------------------------------------------------------------

func TestValidateSpec_CommandMismatch(t *testing.T) {
	cs := &spec.CommandSpec{
		Command: "create wrong",
		Verb:    VerbCreate,
		Noun:    "pipeline",
		Module:  "test",
	}
	vs := verbRegistry[VerbCreate]
	if err := validateVerbNounShape(cs, vs); err == nil || !strings.Contains(err.Error(), "must equal") {
		t.Fatalf("expected command-mismatch error, got: %v", err)
	}
}

func TestValidateSpec_LeafVerbWithNoun(t *testing.T) {
	cs := &spec.CommandSpec{
		Command: "version extra", // command matches verb+noun so the shape check sees the noun
		Verb:    VerbVersion,
		Noun:    "extra",
		Module:  "core",
	}
	vs := verbRegistry[VerbVersion]
	if err := validateVerbNounShape(cs, vs); err == nil || !strings.Contains(err.Error(), "cannot have a noun") {
		t.Fatalf("expected leaf-verb-with-noun error, got: %v", err)
	}
}

func TestValidateSpec_CoreVerbNoNoun(t *testing.T) {
	cs := &spec.CommandSpec{
		Command: "create",
		Verb:    VerbCreate,
		Noun:    "",
		Module:  "test",
	}
	vs := verbRegistry[VerbCreate]
	if err := validateVerbNounShape(cs, vs); err == nil || !strings.Contains(err.Error(), "requires a noun") {
		t.Fatalf("expected core-verb-no-noun error, got: %v", err)
	}
}

func TestValidateSpec_IdPartsOutOfRange(t *testing.T) {
	cs := &spec.CommandSpec{
		Command: "create pipeline",
		Verb:    VerbCreate,
		Noun:    "pipeline",
		Module:  "test",
		IdParts: 5,
	}
	vs := verbRegistry[VerbCreate]
	if err := validateVerbNounShape(cs, vs); err == nil || !strings.Contains(err.Error(), "id_parts") {
		t.Fatalf("expected id_parts error, got: %v", err)
	}
}

func TestValidateSpec_IdFormats(t *testing.T) {
	tests := []struct {
		name    string
		cs      spec.CommandSpec
		wantErr string
	}{
		{"with id_parts", spec.CommandSpec{IdFormats: []string{"<a>/<b>"}, IdParts: 2}, "cannot be combined"},
		{"with id_allow_slash", spec.CommandSpec{IdFormats: []string{"<a>/<b...>"}, IdAllowSlash: true}, "cannot be combined"},
		{"ambiguous set", spec.CommandSpec{IdFormats: []string{"<a>/<b...>", "<c>/<d>"}}, "ambiguous"},
		{"two rest parts", spec.CommandSpec{IdFormats: []string{"<a...>/<b...>"}}, "at most one"},
		{"duplicate names", spec.CommandSpec{IdFormats: []string{"<a>/<a>"}}, "duplicate part name"},
		{"valid", spec.CommandSpec{IdFormats: []string{"<p>/<e>", "<e>"}}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cs := tt.cs
			cs.Command, cs.Verb, cs.Noun, cs.Module = "get thing", VerbGet, "thing", "test"
			err := validateVerbNounShape(&cs, verbRegistry[VerbGet])
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func TestValidateConfirmMode_InvalidValue(t *testing.T) {
	cs := &spec.CommandSpec{Command: "delete pipeline", Verb: VerbDelete, Noun: "pipeline", Module: "test", ConfirmMode: "bad_mode"}
	if err := validateConfirmMode(cs); err == nil || !strings.Contains(err.Error(), "invalid confirm_mode") {
		t.Fatalf("expected invalid confirm_mode error, got: %v", err)
	}
}

func TestValidateConfirmMode_OnListVerb(t *testing.T) {
	cs := &spec.CommandSpec{Command: "list pipeline", Verb: VerbList, VerbHandler: VerbList, Noun: "pipeline", Module: "test", ConfirmMode: spec.ConfirmPrompt}
	if err := validateConfirmMode(cs); err == nil || !strings.Contains(err.Error(), "not supported on list") {
		t.Fatalf("expected confirm_mode-on-list error, got: %v", err)
	}
}

func TestValidateConfirmScopeRequiresMode(t *testing.T) {
	tests := []struct {
		name    string
		mode    string
		wantErr bool
	}{
		{name: "missing mode", wantErr: true},
		{name: "prompt", mode: spec.ConfirmPrompt},
		{name: "confirm id", mode: spec.ConfirmID},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cs := &spec.CommandSpec{Command: "delete pipeline", ConfirmMode: tt.mode, ConfirmScope: `auth.scope`}
			err := validateConfirmMode(cs)
			if tt.wantErr && (err == nil || !strings.Contains(err.Error(), "confirm_scope requires confirm_mode")) {
				t.Fatalf("expected confirm_scope validation error, got: %v", err)
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("valid confirm_scope rejected: %v", err)
			}
		})
	}
}

func TestValidateEndpointConstraints_PagingOnNonList(t *testing.T) {
	cs := &spec.CommandSpec{
		Command: "get pipeline", Verb: VerbGet, VerbHandler: VerbGet, Noun: "pipeline", Module: "test",
		HandlerType: spec.HandlerEndpoint,
		Endpoint: &spec.EndpointSpec{
			Method:   "GET",
			ItemExpr: "it",
			Paging:   &spec.PagingSpec{PagingStrategy: spec.PagingStrategyFlatList},
		},
	}
	if err := validateEndpointConstraints(cs); err == nil || !strings.Contains(err.Error(), "only allowed on list") {
		t.Fatalf("expected paging-on-non-list error, got: %v", err)
	}
}

func TestValidateEndpointConstraints_FailExprVerbs(t *testing.T) {
	tests := []struct {
		verb    string
		ep      spec.EndpointSpec
		wantErr string
	}{
		{verb: VerbDelete, ep: spec.EndpointSpec{Method: "DELETE"}},
		{verb: VerbCreate, ep: spec.EndpointSpec{Method: "POST"}},
		{verb: VerbList, ep: spec.EndpointSpec{Method: "GET", ItemsExpr: "it"}, wantErr: "not allowed on list"},
	}
	for _, tc := range tests {
		t.Run(tc.verb, func(t *testing.T) {
			tc.ep.FailExpr = `it.msg`
			cs := &spec.CommandSpec{
				Command: tc.verb + " thing", Verb: tc.verb, VerbHandler: tc.verb, Noun: "thing", Module: "test",
				HandlerType: spec.HandlerEndpoint, Endpoint: &tc.ep,
			}
			err := validateEndpointConstraints(cs)
			if tc.wantErr == "" && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("err = %v, want containing %q", err, tc.wantErr)
			}
		})
	}
}

func TestValidateEndpointConstraints_BodyPagingNeedsBodyMethod(t *testing.T) {
	cs := &spec.CommandSpec{
		Command: "list thing", Verb: VerbList, VerbHandler: VerbList, Noun: "thing", Module: "test",
		HandlerType: spec.HandlerEndpoint,
		Endpoint: &spec.EndpointSpec{
			Method:    "GET",
			ItemsExpr: "it.items",
			Paging: &spec.PagingSpec{
				PagingStrategy:  spec.PagingStrategyPageIndex,
				PageParamsIn:    spec.PageParamsInBody,
				PageSizeMax:     100,
				PageSizeDefault: 20,
				PageIndexParam:  "pageIndex",
				PageSizeParam:   "pageSize",
				TotalExpr:       "it.total",
			},
		},
	}
	if err := validateEndpointConstraints(cs); err == nil || !strings.Contains(err.Error(), "requires a POST, PUT or PATCH") {
		t.Fatalf("expected body-paging method error, got: %v", err)
	}
	cs.Endpoint.Method = "POST"
	if err := validateEndpointConstraints(cs); err != nil {
		t.Fatalf("POST should be accepted, got: %v", err)
	}
}

func TestValidateEndpointConstraints_ItemsExprOnNonList(t *testing.T) {
	cs := &spec.CommandSpec{
		Command: "get pipeline", Verb: VerbGet, VerbHandler: VerbGet, Noun: "pipeline", Module: "test",
		HandlerType: spec.HandlerEndpoint,
		Endpoint:    &spec.EndpointSpec{Method: "GET", ItemExpr: "it", ItemsExpr: "it.items"},
	}
	if err := validateEndpointConstraints(cs); err == nil || !strings.Contains(err.Error(), "only allowed on list") {
		t.Fatalf("expected items_expr-on-non-list error, got: %v", err)
	}
}

func TestValidateEndpointConstraints_ListMissingItemsExpr(t *testing.T) {
	cs := &spec.CommandSpec{
		Command: "list pipeline", Verb: VerbList, VerbHandler: VerbList, Noun: "pipeline", Module: "test",
		HandlerType: spec.HandlerEndpoint,
		Endpoint:    &spec.EndpointSpec{Method: "GET"},
	}
	if err := validateEndpointConstraints(cs); err == nil || !strings.Contains(err.Error(), "items_expr") {
		t.Fatalf("expected missing items_expr error, got: %v", err)
	}
}

func TestValidateEndpointConstraints_GetMissingItemExpr(t *testing.T) {
	cs := &spec.CommandSpec{
		Command: "get pipeline", Verb: VerbGet, VerbHandler: VerbGet, Noun: "pipeline", Module: "test",
		HandlerType: spec.HandlerEndpoint,
		Endpoint:    &spec.EndpointSpec{Method: "GET"},
	}
	if err := validateEndpointConstraints(cs); err == nil || !strings.Contains(err.Error(), "item_expr") {
		t.Fatalf("expected missing item_expr error, got: %v", err)
	}
}

func TestValidateEndpointConstraints_BodyOnGETNotAllowed(t *testing.T) {
	cs := &spec.CommandSpec{
		Command: "get pipeline", Verb: VerbGet, VerbHandler: VerbGet, Noun: "pipeline", Module: "test",
		HandlerType: spec.HandlerEndpoint,
		Endpoint:    &spec.EndpointSpec{Method: "GET", ItemExpr: "it", BodyParams: map[string]string{"x": "it"}},
	}
	if err := validateEndpointConstraints(cs); err == nil || !strings.Contains(err.Error(), "not allowed on GET") {
		t.Fatalf("expected body-on-GET error, got: %v", err)
	}
}

func TestValidateEndpointConstraints_InvalidFileBody(t *testing.T) {
	cs := &spec.CommandSpec{
		Command: "create pipeline", Verb: VerbCreate, VerbHandler: VerbCreate, Noun: "pipeline", Module: "test",
		HandlerType: spec.HandlerEndpoint,
		Endpoint:    &spec.EndpointSpec{Method: "POST", FileBody: "bad"},
	}
	if err := validateEndpointConstraints(cs); err == nil || !strings.Contains(err.Error(), "invalid file_body") {
		t.Fatalf("expected invalid file_body error, got: %v", err)
	}
}

func TestValidateEndpointConstraints_InvalidContentType(t *testing.T) {
	cs := &spec.CommandSpec{
		Command: "create pipeline", Verb: VerbCreate, VerbHandler: VerbCreate, Noun: "pipeline", Module: "test",
		HandlerType: spec.HandlerEndpoint,
		Endpoint:    &spec.EndpointSpec{Method: "POST", FileBody: spec.FileBodyOptional, ContentType: "text/plain"},
	}
	if err := validateEndpointConstraints(cs); err == nil || !strings.Contains(err.Error(), "invalid content_type") {
		t.Fatalf("expected invalid content_type error, got: %v", err)
	}
}

func TestValidateEndpointConstraints_ContentTypeRequiresFileBody(t *testing.T) {
	cs := &spec.CommandSpec{
		Command: "create pipeline", Verb: VerbCreate, VerbHandler: VerbCreate, Noun: "pipeline", Module: "test",
		HandlerType: spec.HandlerEndpoint,
		Endpoint:    &spec.EndpointSpec{Method: "POST", ContentType: "application/yaml"},
	}
	if err := validateEndpointConstraints(cs); err == nil || !strings.Contains(err.Error(), "content_type requires file_body") {
		t.Fatalf("expected content_type-requires-file_body error, got: %v", err)
	}
}

func TestValidateEndpointConstraints_ContentTypeAllowedWithUpdateStrategy(t *testing.T) {
	cs := &spec.CommandSpec{
		Command: "update trigger", Verb: VerbUpdate, VerbHandler: VerbUpdate, Noun: "trigger", Module: "test",
		HandlerType: spec.HandlerEndpoint,
		Endpoint:    &spec.EndpointSpec{Method: "PUT", ContentType: "application/yaml", UpdateStrategy: spec.UpdateStrategyGetThenPut},
	}
	if err := validateEndpointConstraints(cs); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestValidateEndpointConstraints_FileBodyContentTypeRequiresFileBody(t *testing.T) {
	cs := &spec.CommandSpec{
		Command: "create pipeline", Verb: VerbCreate, VerbHandler: VerbCreate, Noun: "pipeline", Module: "test",
		HandlerType: spec.HandlerEndpoint,
		Endpoint:    &spec.EndpointSpec{Method: "POST", FileBodyContentType: "application/yaml"},
	}
	if err := validateEndpointConstraints(cs); err == nil || !strings.Contains(err.Error(), "file_body_content_type requires file_body") {
		t.Fatalf("expected file_body_content_type-requires-file_body error, got: %v", err)
	}
}

func TestValidateEndpointConstraints_FileBodyWrapRequiresFileBody(t *testing.T) {
	cs := &spec.CommandSpec{
		Command: "create pipeline", Verb: VerbCreate, VerbHandler: VerbCreate, Noun: "pipeline", Module: "test",
		HandlerType: spec.HandlerEndpoint,
		Endpoint:    &spec.EndpointSpec{Method: "POST", FileBodyWrapAsString: "yaml_key"},
	}
	if err := validateEndpointConstraints(cs); err == nil || !strings.Contains(err.Error(), "file_body_wrap_as_string requires file_body") {
		t.Fatalf("expected file_body_wrap error, got: %v", err)
	}
}

func TestValidatePipelineAuth_MissingTokenEnvVar(t *testing.T) {
	cs := &spec.CommandSpec{
		Command: "get pipeline", Verb: VerbGet, VerbHandler: VerbGet, Noun: "pipeline", Module: "test",
		HandlerType:  spec.HandlerEndpoint,
		Endpoint:     &spec.EndpointSpec{Method: "GET", ItemExpr: "it"},
		PipelineAuth: &spec.PipelineAuthSpec{APIURLEnvVar: "HARNESS_HAR_API_URL"},
	}
	if err := validatePipelineAuth(cs); err == nil || !strings.Contains(err.Error(), "requires token_envvar") {
		t.Fatalf("expected missing token_envvar error, got: %v", err)
	}
}

func TestValidatePipelineAuth_MissingURLEnvVar(t *testing.T) {
	cs := &spec.CommandSpec{
		Command: "get pipeline", Verb: VerbGet, VerbHandler: VerbGet, Noun: "pipeline", Module: "test",
		HandlerType:  spec.HandlerEndpoint,
		Endpoint:     &spec.EndpointSpec{Method: "GET", ItemExpr: "it"},
		PipelineAuth: &spec.PipelineAuthSpec{TokenEnvVar: "HARNESS_HAR_TOKEN"},
	}
	if err := validatePipelineAuth(cs); err == nil || !strings.Contains(err.Error(), "requires apiurl_envvar or registryurl_envvar") {
		t.Fatalf("expected missing url envvar error, got: %v", err)
	}
}

// ---------------------------------------------------------------------------
// validatePaging
// ---------------------------------------------------------------------------

func TestValidatePaging(t *testing.T) {
	tests := []struct {
		name       string
		pg         *spec.PagingSpec
		wantErrSub string
	}{
		{
			name:       "unknown strategy",
			pg:         &spec.PagingSpec{PagingStrategy: "banana"},
			wantErrSub: "unknown paging model",
		},
		{
			name: "flat_list passes with no extra fields",
			pg:   &spec.PagingSpec{PagingStrategy: spec.PagingStrategyFlatList},
		},
		{
			name:       "page_index missing page_size_max",
			pg:         &spec.PagingSpec{PagingStrategy: spec.PagingStrategyPageIndex},
			wantErrSub: "page_size_max > 0",
		},
		{
			name:       "page_index missing page_size_default",
			pg:         &spec.PagingSpec{PagingStrategy: spec.PagingStrategyPageIndex, PageSizeMax: 100},
			wantErrSub: "page_size_default > 0",
		},
		{
			name:       "page_index max < default",
			pg:         &spec.PagingSpec{PagingStrategy: spec.PagingStrategyPageIndex, PageSizeMax: 10, PageSizeDefault: 50, PageIndexParam: "p", PageSizeParam: "s"},
			wantErrSub: "page_size_max",
		},
		{
			name:       "page_index missing page_index_param",
			pg:         &spec.PagingSpec{PagingStrategy: spec.PagingStrategyPageIndex, PageSizeMax: 100, PageSizeDefault: 20},
			wantErrSub: "page_index_param",
		},
		{
			name:       "page_index missing page_size_param",
			pg:         &spec.PagingSpec{PagingStrategy: spec.PagingStrategyPageIndex, PageSizeMax: 100, PageSizeDefault: 20, PageIndexParam: "p"},
			wantErrSub: "page_size_param",
		},
		{
			name:       "page_index missing total_expr",
			pg:         &spec.PagingSpec{PagingStrategy: spec.PagingStrategyPageIndex, PageSizeMax: 100, PageSizeDefault: 20, PageIndexParam: "p", PageSizeParam: "s"},
			wantErrSub: "total_expr",
		},
		{
			name: "page_index fully valid passes",
			pg: &spec.PagingSpec{
				PagingStrategy:  spec.PagingStrategyPageIndex,
				PageSizeMax:     100,
				PageSizeDefault: 20,
				PageIndexParam:  "pageIndex",
				PageSizeParam:   "pageSize",
				TotalExpr:       "it.totalItems",
			},
		},
		{
			name: "page_index body mode passes",
			pg: &spec.PagingSpec{
				PagingStrategy:  spec.PagingStrategyPageIndex,
				PageParamsIn:    spec.PageParamsInBody,
				PageSizeMax:     100,
				PageSizeDefault: 20,
				PageIndexParam:  "pageIndex",
				PageSizeParam:   "pageSize",
				TotalExpr:       "it.totalItems",
			},
		},
		{
			name:       "page_params_in body on page_header",
			pg:         &spec.PagingSpec{PagingStrategy: spec.PagingStrategyPageHeader, PageParamsIn: spec.PageParamsInBody, PageSizeMax: 100, PageSizeDefault: 20, PageIndexParam: "p", PageSizeParam: "s"},
			wantErrSub: "only supported by page_index and offset_limit",
		},
		{
			name: "offset_limit body mode passes",
			pg:   &spec.PagingSpec{PagingStrategy: spec.PagingStrategyOffsetLimit, PageParamsIn: spec.PageParamsInBody, PageSizeMax: 100},
		},
		{
			name:       "invalid page_params_in value",
			pg:         &spec.PagingSpec{PagingStrategy: spec.PagingStrategyPageIndex, PageParamsIn: "header", PageSizeMax: 100, PageSizeDefault: 20, PageIndexParam: "p", PageSizeParam: "s", TotalExpr: "it.t"},
			wantErrSub: "invalid page_params_in",
		},
		{
			name:       "page_params_in body on flat_list",
			pg:         &spec.PagingSpec{PagingStrategy: spec.PagingStrategyFlatList, PageParamsIn: spec.PageParamsInBody},
			wantErrSub: "only supported by page_index and offset_limit",
		},
		{
			name:       "invalid page_params_in value on flat_list",
			pg:         &spec.PagingSpec{PagingStrategy: spec.PagingStrategyFlatList, PageParamsIn: "bdy"},
			wantErrSub: "invalid page_params_in",
		},
		{
			name: "offset_limit only needs page_size_max",
			pg: &spec.PagingSpec{
				PagingStrategy: spec.PagingStrategyOffsetLimit,
				PageSizeMax:    100,
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := validatePaging("test command", tc.pg)
			if tc.wantErrSub == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErrSub)
			}
			if !strings.Contains(err.Error(), tc.wantErrSub) {
				t.Fatalf("error = %q, want %q", err, tc.wantErrSub)
			}
		})
	}
}

func TestCheckFunctions_WorkflowRegistered(t *testing.T) {
	r := New()
	wfID := "test:noop"
	r.RegisterWorkflow(wfID, func(*cmdctx.Ctx) error { return nil })
	cs := &spec.CommandSpec{
		Command:     "execute thing",
		Verb:        VerbExecute,
		Noun:        "thing",
		Module:      "test",
		HandlerType: spec.HandlerWorkflow,
		WorkflowID:  wfID,
	}
	if err := r.Register(cs); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if err := r.CheckFunctions(); err != nil {
		t.Fatalf("CheckFunctions() = %v, want nil", err)
	}
}

func TestCheckFunctions_WorkflowMissing(t *testing.T) {
	r := New()
	cs := &spec.CommandSpec{
		Command:     "execute thing",
		Verb:        VerbExecute,
		Noun:        "thing",
		Module:      "test",
		HandlerType: spec.HandlerWorkflow,
		WorkflowID:  "missing_handler",
	}
	if err := r.Register(cs); err != nil {
		t.Fatalf("Register: %v", err)
	}
	err := r.CheckFunctions()
	if err == nil {
		t.Fatal("CheckFunctions() = nil, want error")
	}
	if !strings.Contains(err.Error(), `workflow_id "missing_handler" not registered`) {
		t.Fatalf("CheckFunctions() error %q does not contain expected substring", err)
	}
}

func TestCheckFunctions_SkipsDevOnlyAndExternal(t *testing.T) {
	r := New()
	r.specs[VerbExecute] = append(r.specs[VerbExecute],
		&spec.CommandSpec{
			Command:     "execute devonly",
			Verb:        VerbExecute,
			Noun:        "devonly",
			Module:      "test",
			HandlerType: spec.HandlerWorkflow,
			WorkflowID:  "missing_handler",
			DevOnly:     true,
		},
		&spec.CommandSpec{
			Command:     "execute external",
			Verb:        VerbExecute,
			Noun:        "external",
			Module:      "test",
			HandlerType: spec.HandlerWorkflow,
			WorkflowID:  "missing_handler",
			External:    true,
		},
	)
	if err := r.CheckFunctions(); err != nil {
		t.Fatalf("CheckFunctions() = %v, want nil (DevOnly/External skipped)", err)
	}
}

func TestValidateEndpointConstraints_PatchAlwaysFieldsNeedsGetThenPatch(t *testing.T) {
	for _, strategy := range []string{"", spec.UpdateStrategyGetThenPut} {
		cs := &spec.CommandSpec{
			Command:     "update widget",
			HandlerType: spec.HandlerEndpoint,
			VerbHandler: VerbUpdate,
			Endpoint:    &spec.EndpointSpec{UpdateStrategy: strategy, PatchAlwaysFields: []string{"title"}},
		}
		if err := validateEndpointConstraints(cs); err == nil || !strings.Contains(err.Error(), "patch_always_fields") {
			t.Errorf("update_strategy %q: got %v, want patch_always_fields error", strategy, err)
		}
	}
}

func TestValidateEndpointConstraints_OctetStream(t *testing.T) {
	mk := func(ep *spec.EndpointSpec) *spec.CommandSpec {
		return &spec.CommandSpec{
			Command: "execute repository:upload", Verb: VerbExecute, VerbHandler: VerbExecute, Noun: "repository", Module: "test",
			HandlerType: spec.HandlerEndpoint, Endpoint: ep,
		}
	}
	base := func() *spec.EndpointSpec {
		return &spec.EndpointSpec{Method: "POST", FileBody: spec.FileBodyRequired, ContentType: "application/octet-stream"}
	}
	if err := validateEndpointConstraints(mk(base())); err != nil {
		t.Fatalf("valid octet-stream endpoint rejected: %v", err)
	}
	cases := map[string]func(*spec.EndpointSpec){
		"file_body optional":       func(e *spec.EndpointSpec) { e.FileBody = spec.FileBodyOptional },
		"file_body_content_type":   func(e *spec.EndpointSpec) { e.FileBodyContentType = "application/yaml" },
		"file_body_wrap_as_string": func(e *spec.EndpointSpec) { e.FileBodyWrapAsString = "k"; e.FileBodyContentType = "application/yaml" },
		"file_body_yaml_envelope":  func(e *spec.EndpointSpec) { e.FileBodyYamlEnvelope = "service" },
		"update_body_wrap":         func(e *spec.EndpointSpec) { e.UpdateBodyWrap = "k" },
		"create_body_wrap":         func(e *spec.EndpointSpec) { e.CreateBodyWrap = "k" },
		"GET method":               func(e *spec.EndpointSpec) { e.Method = "GET" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			ep := base()
			mutate(ep)
			if err := validateEndpointConstraints(mk(ep)); err == nil || !strings.Contains(err.Error(), "octet-stream") {
				t.Fatalf("expected octet-stream error, got: %v", err)
			}
		})
	}
}

func TestValidateEndpointConstraints_UpdateBodyInit(t *testing.T) {
	tests := []struct {
		name    string
		ep      *spec.EndpointSpec
		wantErr string
	}{
		{"requires_file_body", &spec.EndpointSpec{Method: "PUT", UpdateBodyInit: map[string]string{"id": "ctx.id"}}, "requires file_body"},
		{"requires_put_or_patch", &spec.EndpointSpec{Method: "POST", FileBody: spec.FileBodyOptional, UpdateBodyInit: map[string]string{"id": "ctx.id"}}, "PUT or PATCH"},
		{"requires_json_body", &spec.EndpointSpec{Method: "PUT", FileBody: spec.FileBodyOptional, FileBodyWrapAsString: "yaml", UpdateBodyInit: map[string]string{"id": "ctx.id"}}, "JSON -f body"},
		{"valid", &spec.EndpointSpec{Method: "PUT", FileBody: spec.FileBodyOptional, UpdateBodyInit: map[string]string{"id": "ctx.id"}}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cs := &spec.CommandSpec{
				Command: "update thing", Verb: VerbUpdate, VerbHandler: VerbUpdate, Noun: "thing", Module: "test",
				HandlerType: spec.HandlerEndpoint, Endpoint: tc.ep,
			}
			err := validateEndpointConstraints(cs)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want containing %q", err, tc.wantErr)
			}
		})
	}
}

func TestValidateSpec_AllowMultiId(t *testing.T) {
	tests := []struct {
		name    string
		verb    string
		cs      spec.CommandSpec
		wantErr string
	}{
		{"valid on delete", VerbDelete, spec.CommandSpec{}, ""},
		{"valid on execute", VerbExecute, spec.CommandSpec{}, ""},
		{"on get", VerbGet, spec.CommandSpec{}, "only supported on delete and execute"},
		{"with no_id", VerbDelete, spec.CommandSpec{NoId: true}, "cannot be combined"},
		{"with id_parts", VerbDelete, spec.CommandSpec{IdParts: 2}, "cannot be combined"},
		{"with id_formats", VerbDelete, spec.CommandSpec{IdFormats: []string{"<a>"}}, "cannot be combined"},
		{"with has_args", VerbDelete, spec.CommandSpec{HasArgs: true}, "cannot be combined"},
		{"with flags_builtin.set", VerbDelete, spec.CommandSpec{BuiltinFlags: spec.BuiltinFlags{Set: true}}, "cannot be combined"},
		{"with confirm_id", VerbDelete, spec.CommandSpec{ConfirmMode: spec.ConfirmID}, "cannot be combined"},
		{"with confirm prompt", VerbDelete, spec.CommandSpec{ConfirmMode: spec.ConfirmPrompt}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cs := tt.cs
			cs.Command, cs.Verb, cs.VerbHandler, cs.Noun, cs.Module = tt.verb+" thing", tt.verb, tt.verb, "thing", "test"
			cs.AllowMultiId = true
			err := validateVerbNounShape(&cs, verbRegistry[tt.verb])
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want %q", err, tt.wantErr)
			}
		})
	}
}
