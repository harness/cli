// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package registry

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/console"
	"github.com/harness/cli/v3/pkg/spec"
)

func typeInto(c *uiConfirm, s string) {
	for _, r := range s {
		c.handleKey(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
}

func plainUIConfirm(view string) string {
	plain := strings.ReplaceAll(console.StripANSI(view), "│", "")
	return strings.Join(strings.Fields(plain), " ")
}

func TestUIConfirmPromptDefaultsToNo(t *testing.T) {
	cs := &spec.CommandSpec{Verb: VerbDelete, Noun: "thing", ConfirmMode: spec.ConfirmPrompt}
	for key, want := range map[string]uiConfirmResult{
		"y": uiConfirmAccepted, "n": uiConfirmCancelled, "enter": uiConfirmCancelled,
		"esc": uiConfirmCancelled, "x": uiConfirmPending,
	} {
		msg := tea.KeyPressMsg{Text: key}
		switch key {
		case "enter":
			msg = tea.KeyPressMsg{Code: tea.KeyEnter}
		case "esc":
			msg = tea.KeyPressMsg{Code: tea.KeyEscape}
		}
		if got := newUIConfirm(cs, "a/b", "").handleKey(msg); got != want {
			t.Errorf("key %q: got %v want %v", key, got, want)
		}
	}
}

func TestUIConfirmIDMismatchKeepsModalOpen(t *testing.T) {
	cs := &spec.CommandSpec{Verb: VerbDelete, Noun: "thing", ConfirmMode: spec.ConfirmID}
	c := newUIConfirm(cs, "repo/7", "")
	typeInto(c, "repo/8")
	if got := c.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter}); got != uiConfirmPending || c.err == "" {
		t.Fatalf("mismatch: got %v err %q", got, c.err)
	}
	c.handleKey(tea.KeyPressMsg{Code: tea.KeyBackspace})
	if c.err != "" || c.typed != "repo/" {
		t.Fatalf("editing must clear the error and trim: typed %q err %q", c.typed, c.err)
	}
	typeInto(c, "7")
	if got := c.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter}); got != uiConfirmAccepted {
		t.Fatalf("matching id: got %v", got)
	}
}

func TestUIConfirmIDEscCancels(t *testing.T) {
	cs := &spec.CommandSpec{Verb: VerbDelete, Noun: "thing", ConfirmMode: spec.ConfirmID}
	c := newUIConfirm(cs, "x", "")
	typeInto(c, "x")
	if got := c.handleKey(tea.KeyPressMsg{Code: tea.KeyEscape}); got != uiConfirmCancelled {
		t.Fatalf("got %v", got)
	}
}

func TestUIConfirmScopeText(t *testing.T) {
	for _, tt := range []struct {
		name     string
		mode     string
		unscoped string
		scoped   string
	}{
		{
			name:     "prompt",
			mode:     spec.ConfirmPrompt,
			unscoped: `Deleting "item-1" — are you sure?`,
			scoped:   `Deleting "item-1" in environment prod — are you sure?`,
		},
		{
			name:     "confirm id",
			mode:     spec.ConfirmID,
			unscoped: "Deleting thing \"item-1\"\nThis action is not recoverable.",
			scoped:   "Deleting thing \"item-1\" in environment prod\nThis action is not recoverable.",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cs := &spec.CommandSpec{Verb: VerbDelete, Noun: "thing", ConfirmMode: tt.mode}
			base := newUIConfirm(cs, "item-1", "").view()
			plain := plainUIConfirm(base)
			if !strings.Contains(plain, strings.Join(strings.Fields(tt.unscoped), " ")) {
				t.Fatalf("unscoped confirmation lost existing text: %q", plain)
			}
			for _, expression := range []string{"", `''`} {
				scope, err := evaluateConfirmScope(&cmdctx.Ctx{}, expression)
				if err != nil {
					t.Fatal(err)
				}
				if got := newUIConfirm(cs, "item-1", scope).view(); got != base {
					t.Fatalf("expression %q changed unscoped view", expression)
				}
			}
			scope, err := evaluateConfirmScope(&cmdctx.Ctx{FlagValues: map[string]any{"env": "prod"}}, `"environment " + flags.env`)
			if err != nil {
				t.Fatal(err)
			}
			plain = plainUIConfirm(newUIConfirm(cs, "item-1", scope).view())
			if !strings.Contains(plain, strings.Join(strings.Fields(tt.scoped), " ")) {
				t.Fatalf("scoped confirmation = %q, want text %q", plain, tt.scoped)
			}
		})
	}
}
