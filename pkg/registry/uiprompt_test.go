// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package registry

import (
	"context"
	"errors"
	"io"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"

	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/spec"
)

func promptTestModel(text string) uiTableModel {
	in := textarea.New()
	in.SetValue(text)
	return uiTableModel{
		width: 80, height: 24,
		getCs:      &spec.CommandSpec{Noun: "thing"},
		detailMode: true,
		prompt:     &uiPrompt{uc: spec.UICommand{InputFlag: "comment"}, cs: &spec.CommandSpec{Verb: VerbExecute, Noun: "thing"}, id: "x", input: in},
	}
}

func ctrlS() tea.KeyPressMsg { return tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl} }

func TestPromptKeys(t *testing.T) {
	for _, text := range []string{"", "ship it"} {
		m, cmd := promptTestModel(text).handlePromptKey(ctrlS())
		if cmd == nil || !m.prompt.busy {
			t.Fatalf("ctrl+s with %q: cmd=%v busy=%v", text, cmd != nil, m.prompt.busy)
		}
	}
	busy := promptTestModel("ship it")
	busy.prompt.busy = true
	if m, cmd := busy.handlePromptKey(tea.KeyPressMsg{Code: tea.KeyEscape}); cmd != nil || m.prompt == nil {
		t.Fatal("esc must not close the box while the command runs")
	}
	m, _ := promptTestModel("ship it").handlePromptKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.prompt != nil {
		t.Fatal("esc must close the box")
	}
}

func TestPromptDone(t *testing.T) {
	m, cmd := promptTestModel("ship it").finishPrompt(uiPromptDoneMsg{err: errors.New("boom")})
	if cmd != nil || m.prompt == nil || m.prompt.busy || m.prompt.err != "boom" || m.prompt.input.Value() != "ship it" || m.promptDone {
		t.Fatalf("after error: prompt=%+v done=%v", m.prompt, m.promptDone)
	}
	m, cmd = promptTestModel("ship it").finishPrompt(uiPromptDoneMsg{})
	if cmd == nil || m.prompt != nil || !m.promptDone {
		t.Fatalf("after success: cmd=%v prompt=%v done=%v", cmd != nil, m.prompt != nil, m.promptDone)
	}
}

func TestPromptFlagValues(t *testing.T) {
	cs := &spec.CommandSpec{Flags: []spec.Flag{
		{Name: "comment"},
		{Name: "kind", Default: "approve"},
		{Name: "force", IsBool: true},
		{Name: "tags", IsMulti: true},
	}}
	fv, provided := promptFlagValues(cs, "comment", "")
	want := map[string]any{"comment": "", "kind": "approve", "force": false, "tags": []string{}}
	if !reflect.DeepEqual(fv, want) {
		t.Fatalf("defaults: got %v want %v", fv, want)
	}
	if !provided["comment"] || provided["kind"] {
		t.Fatalf("provided: %v", provided)
	}
}

func TestRunPromptCommandRejectsNonScalarInputFlag(t *testing.T) {
	for name, f := range map[string]spec.Flag{
		"multi": {Name: "comment", IsMulti: true},
		"array": {Name: "comment", IsArray: true},
	} {
		cs := &spec.CommandSpec{Verb: VerbExecute, Noun: "thing", Flags: []spec.Flag{f}}
		err := runPromptCommand(nil, &uiPromptRun{uc: spec.UICommand{InputFlag: "comment"}, cs: cs})
		if err == nil || !strings.Contains(err.Error(), "single-value flag") {
			t.Fatalf("%s input flag: got %v", name, err)
		}
	}
}

func TestPromptConfirmModal(t *testing.T) {
	press := func(m uiTableModel, msgs ...tea.KeyPressMsg) (uiTableModel, tea.Cmd) {
		var cmd tea.Cmd
		for _, msg := range msgs {
			m, cmd = m.handlePromptKey(msg)
		}
		return m, cmd
	}
	enter := tea.KeyPressMsg{Code: tea.KeyEnter}
	esc := tea.KeyPressMsg{Code: tea.KeyEscape}
	key := func(r rune) tea.KeyPressMsg { return tea.KeyPressMsg{Code: r, Text: string(r)} }

	confirmID := func() uiTableModel {
		m := promptTestModel("ship it")
		m.prompt.cs.ConfirmMode = spec.ConfirmID
		return m
	}
	m, cmd := press(confirmID(), ctrlS())
	if cmd != nil || m.prompt.busy || m.prompt.confirm == nil {
		t.Fatalf("ctrl+s must open the modal without running: cmd=%v busy=%v", cmd != nil, m.prompt.busy)
	}
	m, cmd = press(m, key('n'), enter)
	if cmd != nil || m.prompt.busy || m.prompt.confirm == nil || m.prompt.confirm.err == "" {
		t.Fatalf("wrong id must keep the modal open: cmd=%v busy=%v", cmd != nil, m.prompt.busy)
	}
	m, cmd = press(m, esc)
	if cmd != nil || m.prompt == nil || m.prompt.confirm != nil || m.prompt.input.Value() != "ship it" {
		t.Fatal("esc must return to the text box with the text kept")
	}
	m, cmd = press(m, ctrlS(), key('x'), enter)
	if cmd == nil || !m.prompt.busy || m.prompt.confirm != nil {
		t.Fatalf("matching id must run: cmd=%v busy=%v", cmd != nil, m.prompt.busy)
	}

	confirmYN := promptTestModel("ship it")
	confirmYN.prompt.cs.ConfirmMode = spec.ConfirmPrompt
	m, cmd = press(confirmYN, ctrlS(), enter)
	if cmd != nil || m.prompt.busy || m.prompt.confirm != nil {
		t.Fatal("enter must cancel the y/N modal")
	}
	m, cmd = press(m, ctrlS(), key('y'))
	if cmd == nil || !m.prompt.busy {
		t.Fatal("y must run")
	}
}

func confirmScopePromptModel(expression string) uiTableModel {
	m := promptTestModel("prod")
	m.ctx = &cmdctx.Ctx{Context: context.Background()}
	m.prompt.cs.NoAuth = true
	m.prompt.cs.Flags = []spec.Flag{{Name: "comment"}}
	m.prompt.cs.ConfirmMode = spec.ConfirmPrompt
	m.prompt.cs.ConfirmScope = expression
	return m
}

func confirmResolverPromptModel(expression string, resolverErr error) (uiTableModel, *int) {
	m := confirmScopePromptModel(expression)
	m.prompt.cs.NoAuth = false
	m.prompt.cs.Flags = []spec.Flag{
		{Name: "comment"},
		{Name: "environment", Default: "raw", FlagResolveFn: "test:confirm-environment"},
	}
	m.prompt.cs.Endpoint = &spec.EndpointSpec{
		Method:        "DELETE",
		Path:          "/things/{{ctx.id}}",
		QueryParams:   map[string]string{"environment": "flags.environment"},
		TextFormatter: "test:confirm-text",
	}
	r := New()
	r.RegisterTextFormatter("test:confirm-text", func(io.Writer, cmdctx.DataAccessor) error { return nil })
	resolverCalls := 0
	registerConfirmScopeResolver(r, &resolverCalls, resolverErr)
	m.ctx.Resolver = r
	return m, &resolverCalls
}

func TestPromptConfirmScopeEvaluationAndDisplay(t *testing.T) {
	m, cmd := confirmScopePromptModel(`"environment " + flags.comment`).handlePromptKey(ctrlS())
	if cmd != nil || m.prompt.confirm == nil || m.prompt.commandCtx == nil {
		t.Fatalf("scope evaluation must prepare the modal without running: cmd=%v confirm=%v", cmd != nil, m.prompt.confirm)
	}
	plain := plainUIConfirm(m.prompt.confirm.view())
	if !strings.Contains(plain, `Executing "x" in environment prod — are you sure?`) {
		t.Fatalf("confirmation does not include evaluated scope: %q", plain)
	}
	prepared := m.prompt.commandCtx
	m, cmd = m.handlePromptKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	if cmd != nil || m.prompt.confirm != nil || m.prompt.commandCtx != nil {
		t.Fatal("cancel must close the modal and discard the prepared command")
	}
	select {
	case <-prepared.Context.Done():
	default:
		t.Fatal("cancel did not release the prepared command context")
	}
	m, cmd = m.handlePromptKey(ctrlS())
	if cmd != nil || m.prompt.confirm == nil {
		t.Fatal("submitting after cancellation must rebuild the confirmation")
	}
	m, cmd = m.handlePromptKey(tea.KeyPressMsg{Code: 'y', Text: "y"})
	if cmd == nil || !m.prompt.busy || m.prompt.commandCtx != nil {
		t.Fatal("acceptance must run with the prepared context")
	}
}

func TestPromptConfirmScopeResolverTimingAndExecution(t *testing.T) {
	for _, tt := range []struct {
		name       string
		expression string
	}{
		{name: "with scope", expression: `"environment " + flags.environment`},
		{name: "without scope"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			srv, requests := sequenceServer(t, []string{`{}`})
			setConfirmScopeTestAuth(t, srv.URL)
			m, resolverCalls := confirmResolverPromptModel(tt.expression, nil)
			m, cmd := m.handlePromptKey(ctrlS())
			if cmd != nil || m.prompt.confirm == nil || *resolverCalls != 0 || len(*requests) != 0 {
				t.Fatalf("submit resolved or ran before acceptance: cmd=%v resolver calls=%d requests=%d", cmd != nil, *resolverCalls, len(*requests))
			}
			var prepared *cmdctx.Ctx
			if tt.expression != "" {
				prepared = m.prompt.commandCtx
				if prepared == nil || prepared.FlagValues["environment"] != "raw" {
					t.Fatalf("raw command context = %+v", prepared)
				}
				plain := plainUIConfirm(m.prompt.confirm.view())
				if !strings.Contains(plain, `Executing "x" in environment raw — are you sure?`) {
					t.Fatalf("confirmation does not use raw flag value: %q", plain)
				}
				t.Cleanup(func() { prepared.CancelFn(nil) })
			}

			m, cmd = m.handlePromptKey(tea.KeyPressMsg{Code: 'y', Text: "y"})
			if cmd == nil || !m.prompt.busy || *resolverCalls != 0 {
				t.Fatalf("acceptance must schedule unresolved command: cmd=%v busy=%v resolver calls=%d", cmd != nil, m.prompt.busy, *resolverCalls)
			}
			done, ok := cmd().(uiPromptDoneMsg)
			if !ok || done.err != nil {
				t.Fatalf("command error = %v, want success", done.err)
			}
			if *resolverCalls != 1 {
				t.Fatalf("resolver calls = %d, want 1 after acceptance", *resolverCalls)
			}
			if len(*requests) != 1 {
				t.Fatalf("requests = %d, want 1", len(*requests))
			}
			query, err := url.ParseQuery((*requests)[0].rawQuery)
			if err != nil || query.Get("environment") != "resolved" {
				t.Fatalf("request query = %q, want resolved flag", (*requests)[0].rawQuery)
			}
			if prepared != nil && prepared.FlagValues["environment"] != "resolved" {
				t.Fatalf("prepared flag = %v, want resolved", prepared.FlagValues["environment"])
			}
		})
	}
}

func TestPromptConfirmScopeErrorPreventsResolverAndModal(t *testing.T) {
	srv, requests := sequenceServer(t, nil)
	setConfirmScopeTestAuth(t, srv.URL)
	m, resolverCalls := confirmResolverPromptModel("unknownConfirmScopeName", nil)
	m, cmd := m.handlePromptKey(ctrlS())
	if cmd != nil || m.prompt.confirm != nil || m.prompt.busy || m.prompt.commandCtx != nil {
		t.Fatalf("failing scope must not open a modal or run: cmd=%v confirm=%v busy=%v", cmd != nil, m.prompt.confirm, m.prompt.busy)
	}
	if !strings.Contains(m.prompt.err, "evaluating confirm_scope") {
		t.Fatalf("error = %q, want confirm_scope evaluation failure", m.prompt.err)
	}
	if *resolverCalls != 0 || len(*requests) != 0 {
		t.Fatalf("resolver calls = %d, requests = %d; want zero", *resolverCalls, len(*requests))
	}
}

func TestPromptConfirmScopeEvaluationFailureCancelsContext(t *testing.T) {
	m := confirmScopePromptModel("unknownConfirmScopeName")
	p := m.prompt
	commandCtx, err := buildPromptCommandCtx(m.ctx, &uiPromptRun{uc: p.uc, cs: p.cs, id: p.id, text: p.input.Value()})
	if err != nil {
		t.Fatal(err)
	}
	p.commandCtx = commandCtx
	if _, err := p.evaluateConfirmScope(); err == nil || !strings.Contains(err.Error(), "evaluating confirm_scope") {
		t.Fatalf("error = %v, want evaluation failure", err)
	}
	if p.commandCtx != nil {
		t.Fatal("evaluation failure retained command context")
	}
	select {
	case <-commandCtx.Context.Done():
	default:
		t.Fatal("evaluation failure did not cancel command context")
	}
}

func TestPromptConfirmScopeCtrlCCancelsPreparedContext(t *testing.T) {
	m, cmd := confirmScopePromptModel(`"environment " + flags.comment`).handlePromptKey(ctrlS())
	if cmd != nil || m.prompt.commandCtx == nil {
		t.Fatal("scope submission did not prepare a command context")
	}
	prepared := m.prompt.commandCtx
	m, cmd = m.handlePromptKey(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	if cmd == nil || m.prompt.commandCtx != nil {
		t.Fatal("ctrl+c must quit and discard the prepared context")
	}
	select {
	case <-prepared.Context.Done():
	default:
		t.Fatal("ctrl+c did not cancel the prepared context")
	}
}

func TestPromptConfirmScopePreparationErrorsCancelContext(t *testing.T) {
	for _, tt := range []struct {
		name        string
		resolverErr error
		required    bool
		wantErr     string
	}{
		{name: "resolver", resolverErr: errors.New("resolver stopped"), wantErr: "resolver stopped"},
		{name: "required flag", required: true, wantErr: "flag --required_flag is required"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			srv, requests := sequenceServer(t, nil)
			setConfirmScopeTestAuth(t, srv.URL)
			m, resolverCalls := confirmResolverPromptModel(`"environment " + flags.environment`, tt.resolverErr)
			if tt.required {
				m.prompt.cs.Flags = append(m.prompt.cs.Flags, spec.Flag{Name: "required_flag", Required: true})
			}
			m, cmd := m.handlePromptKey(ctrlS())
			if cmd != nil || m.prompt.commandCtx == nil || *resolverCalls != 0 {
				t.Fatalf("submission prepared incorrectly: cmd=%v context=%v resolver calls=%d", cmd != nil, m.prompt.commandCtx != nil, *resolverCalls)
			}
			prepared := m.prompt.commandCtx
			m, cmd = m.handlePromptKey(tea.KeyPressMsg{Code: 'y', Text: "y"})
			if cmd == nil || *resolverCalls != 0 {
				t.Fatalf("acceptance must defer resolution: cmd=%v resolver calls=%d", cmd != nil, *resolverCalls)
			}
			done, ok := cmd().(uiPromptDoneMsg)
			if !ok || done.err == nil || !strings.Contains(done.err.Error(), tt.wantErr) {
				t.Fatalf("command error = %v, want %q", done.err, tt.wantErr)
			}
			if *resolverCalls != 1 || len(*requests) != 0 {
				t.Fatalf("resolver calls = %d, requests = %d; want 1 and 0", *resolverCalls, len(*requests))
			}
			select {
			case <-prepared.Context.Done():
			default:
				t.Fatal("preparation error did not cancel command context")
			}
		})
	}
}

func TestPromptConfirmModalIgnoresPaste(t *testing.T) {
	m := promptTestModel("ship it")
	m.prompt.input.Focus()
	m.prompt.cs.ConfirmMode = spec.ConfirmID
	m, _ = m.handlePromptKey(ctrlS())
	for range 2 {
		newModel, _ := m.Update(tea.PasteMsg{Content: "x"})
		m = newModel.(uiTableModel)
	}
	if m.prompt.input.Value() != "ship it" || m.prompt.confirm.typed != "" {
		t.Fatalf("paste must be ignored: text=%q typed=%q", m.prompt.input.Value(), m.prompt.confirm.typed)
	}
	m, _ = m.handlePromptKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	newModel, _ := m.Update(tea.PasteMsg{Content: "!"})
	if got := newModel.(uiTableModel).prompt.input.Value(); got != "ship it!" {
		t.Fatalf("paste into the text box must still work once the modal is closed: %q", got)
	}
}
