// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package registry

import (
	"fmt"
	"os"
	"strings"

	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/spec"
	"github.com/harness/cli/v3/pkg/tui"
)

const (
	uiPromptHeight = 6
	// uiPromptChrome is the width taken by the box border and padding.
	uiPromptChrome = 6
)

// uiPrompt is the text box opened by a "prompt" ui_commands entry.
type uiPrompt struct {
	uc    spec.UICommand
	cs    *spec.CommandSpec
	id    string
	input textarea.Model
	busy  bool
	err   string
	// confirm is the open confirm_mode modal, nil when none.
	confirm    *uiConfirm
	commandCtx *cmdctx.Ctx
}

func (p *uiPrompt) discardCommandCtx() {
	if p.commandCtx != nil && p.commandCtx.CancelFn != nil {
		p.commandCtx.CancelFn(nil)
	}
	p.commandCtx = nil
}

func (p *uiPrompt) evaluateConfirmScope() (string, error) {
	scope, err := evaluateConfirmScope(p.commandCtx, p.cs.ConfirmScope)
	if err != nil {
		p.discardCommandCtx()
	}
	return scope, err
}

// uiPromptDoneMsg is sent when the target command of a submitted prompt returns.
type uiPromptDoneMsg struct{ err error }

// uiPromptRun is a submitted prompt.
type uiPromptRun struct {
	uc         spec.UICommand
	cs         *spec.CommandSpec
	id         string
	text       string
	commandCtx *cmdctx.Ctx
}

func (m uiTableModel) openPrompt(uc spec.UICommand) (uiTableModel, tea.Cmd) {
	var cs *spec.CommandSpec
	if m.ctx.Resolver != nil {
		cs = m.ctx.Resolver.GetSpec(uc.Verb, uc.Noun)
	}
	if cs == nil || cs.Endpoint == nil {
		m.detail.err = fmt.Sprintf("%s %s is not an endpoint command; cannot prompt", uc.Verb, uc.Noun)
		return m, nil
	}
	in := textarea.New()
	in.ShowLineNumbers = false
	in.Prompt = ""
	in.SetWidth(max(m.width-uiPromptChrome, 20))
	in.SetHeight(uiPromptHeight)
	in.Focus()
	m.prompt = &uiPrompt{uc: uc, cs: cs, id: m.detail.id, input: in}
	return m, nil
}

func (m uiTableModel) handlePromptKey(msg tea.KeyPressMsg) (uiTableModel, tea.Cmd) {
	p := m.prompt
	key := msg.String()
	if key == "ctrl+c" {
		p.discardCommandCtx()
		return m, tea.Quit
	}
	if p.busy {
		return m, nil
	}
	if p.confirm != nil {
		switch p.confirm.handleKey(msg) {
		case uiConfirmAccepted:
			p.confirm = nil
			return m, m.startPrompt()
		case uiConfirmCancelled:
			p.confirm = nil
			p.discardCommandCtx()
		}
		return m, nil
	}
	switch key {
	case "esc":
		p.discardCommandCtx()
		m.prompt = nil
		return m, nil
	case "ctrl+s":
		if p.cs.ConfirmMode != spec.ConfirmNone {
			scope := ""
			if p.cs.ConfirmScope != "" {
				run := &uiPromptRun{uc: p.uc, cs: p.cs, id: p.id, text: p.input.Value()}
				commandCtx, err := buildPromptCommandCtx(m.ctx, run)
				if err != nil {
					p.err = err.Error()
					return m, nil
				}
				p.commandCtx = commandCtx
				scope, err = p.evaluateConfirmScope()
				if err != nil {
					p.err = err.Error()
					return m, nil
				}
			}
			p.err = ""
			p.confirm = newUIConfirm(p.cs, p.id, scope)
			return m, nil
		}
		return m, m.startPrompt()
	}
	p.err = ""
	var cmd tea.Cmd
	p.input, cmd = p.input.Update(msg)
	return m, cmd
}

func (m uiTableModel) startPrompt() tea.Cmd {
	p := m.prompt
	p.busy = true
	p.err = ""
	run := &uiPromptRun{uc: p.uc, cs: p.cs, id: p.id, text: p.input.Value(), commandCtx: p.commandCtx}
	p.commandCtx = nil
	ctx := m.ctx
	return func() tea.Msg { return uiPromptDoneMsg{err: runPromptCommand(ctx, run)} }
}

// finishPrompt quits to the origin screen on success; on failure it keeps the
// box open with the typed text.
func (m uiTableModel) finishPrompt(msg uiPromptDoneMsg) (uiTableModel, tea.Cmd) {
	if m.prompt == nil {
		return m, nil
	}
	if msg.err != nil {
		m.prompt.busy = false
		m.prompt.err = msg.err.Error()
		return m, nil
	}
	m.prompt = nil
	m.promptDone = true
	return m, tea.Quit
}

// promptFlagValues builds the target's flag values: spec defaults first, then
// the typed text under input_flag.
func promptFlagValues(cs *spec.CommandSpec, inputFlag, text string) (map[string]any, map[string]bool) {
	fv := make(map[string]any, len(cs.Flags))
	provided := make(map[string]bool, len(cs.Flags))
	for _, f := range cs.Flags {
		switch {
		case f.IsBool:
			fv[f.Name] = false
		case f.IsMulti:
			fv[f.Name] = []string{}
		case f.IsArray:
			fv[f.Name] = parseArrayFlag(f.Default)
		default:
			fv[f.Name] = f.Default
		}
		provided[f.Name] = false
	}
	for _, f := range cs.Flags {
		if f.Name != inputFlag {
			continue
		}
		fv[f.Name] = text
		provided[f.Name] = true
	}
	return fv, provided
}

func buildPromptCommandCtx(ctx *cmdctx.Ctx, run *uiPromptRun) (*cmdctx.Ctx, error) {
	cs := run.cs
	if f := findFlag(cs, run.uc.InputFlag); f == nil || f.IsMulti || f.IsArray {
		return nil, fmt.Errorf("input_flag %q must be a single-value flag of %s %s", run.uc.InputFlag, cs.Verb, cs.Noun)
	}
	fv, provided := promptFlagValues(cs, run.uc.InputFlag, run.text)
	profile, org, project := scopeFromCtx(ctx)
	link := &cmdctx.UILink{
		Verb: cs.Verb, Noun: cs.Noun, Id: run.id, Level: ctx.Level,
		Profile: profile, Org: org, Project: project,
		FlagValues: fv, ProvidedFlags: provided,
		Screen: cmdctx.ScreenDetailForGet,
	}
	if cs.RequiresParentId {
		link.Screen = cmdctx.ScreenTable
	}
	pctx, err := buildLinkCtx(ctx, link, cs)
	if err != nil {
		return nil, err
	}
	pctx.FormatFlags.OutFile = os.DevNull
	return pctx, nil
}

func preparePromptCommand(ctx *cmdctx.Ctx, run *uiPromptRun) (result *cmdctx.Ctx, resultErr error) {
	pctx := run.commandCtx
	if pctx == nil {
		var err error
		pctx, err = buildPromptCommandCtx(ctx, run)
		if err != nil {
			return nil, err
		}
	}
	defer func() {
		if resultErr != nil && pctx.CancelFn != nil {
			pctx.CancelFn(resultErr)
		}
	}()
	if err := resolveFlagValues(pctx, run.cs); err != nil {
		return nil, err
	}
	for _, f := range run.cs.Flags {
		if !f.Required || f.Name == run.uc.InputFlag {
			continue
		}
		if v, _ := pctx.FlagValues[f.Name].(string); v == "" && !f.IsBool && !f.IsMulti && !f.IsArray {
			return nil, fmt.Errorf("flag --%s is required", f.Name)
		}
	}
	return pctx, nil
}

// runPromptCommand runs the prompt's target as a link-style hop with the typed
// text, through the same error reporting as the CLI. Its output is discarded
// because the TUI owns the screen.
func runPromptCommand(ctx *cmdctx.Ctx, run *uiPromptRun) error {
	pctx, err := preparePromptCommand(ctx, run)
	if err != nil {
		return err
	}
	_, err = RunEndpoint(pctx, run.cs.Endpoint)
	return err
}

func (m uiTableModel) promptView() string {
	p := m.prompt
	accent := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(tui.CLIAccent))
	subtle := lipgloss.NewStyle().Foreground(lipgloss.Color(tui.CLITextMuted))

	noun := strings.ReplaceAll(m.activeDetailCs().Noun, "_", " ")
	var b strings.Builder
	b.WriteString(accent.Render(tui.TruncateANSI(fmt.Sprintf("get %s  %s", noun, p.id), m.width-1)) + "\n\n")

	box := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color(tui.CLIAccent)).
		Padding(0, 1).
		Render(accent.Render(uiCommandHintLabel(p.uc)) + "\n" + p.input.View())
	b.WriteString(box + "\n\n")
	switch {
	case p.busy:
		b.WriteString(subtle.Render("  Submitting…") + "\n")
	case p.err != "":
		b.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color(tui.CLIError)).Render("  error: "+p.err) + "\n")
		b.WriteString(subtle.Render("  ctrl+s submit  esc cancel") + "\n")
	default:
		b.WriteString(subtle.Render("  ctrl+s submit  esc cancel") + "\n")
	}
	return b.String()
}
