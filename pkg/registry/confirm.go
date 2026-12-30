// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package registry

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/harness/cli/v3/pkg/spec"
)

func verbGerund(verb string) string {
	g := verb + "ing"
	if vs, ok := verbRegistry[verb]; ok && vs.Gerund != "" {
		g = vs.Gerund
	}
	return strings.ToUpper(g[:1]) + g[1:]
}

// runConfirmGate enforces the confirmation prompt for delete commands.
// It returns an error if the user declines or input cannot be read.
// It is a no-op when mode is ConfirmNone or force is true.
func runConfirmGate(mode string, verb string, noun string, id string, scope string, isTTY bool, force bool) error {
	return runConfirmGateIO(mode, verb, noun, id, scope, isTTY, force, os.Stdin, os.Stderr)
}

func runConfirmGateIO(mode string, verb string, noun string, id string, scope string, isTTY bool, force bool, stdin io.Reader, stderr io.Writer) error {
	if mode == spec.ConfirmNone {
		return nil
	}
	if force {
		return nil
	}
	if !isTTY {
		return fmt.Errorf("Request canceled: stdin is not a terminal; re-run with --force to skip this prompt")
	}

	gerund := verbGerund(verb)

	switch mode {
	case spec.ConfirmPrompt:
		fmt.Fprintf(stderr, "%s %s — are you sure? [y/N]: ", gerund, confirmTarget(id, scope))
		line, err := readLine(stdin)
		fmt.Fprintln(stderr)
		if err != nil {
			return fmt.Errorf("Reading confirmation: %w", err)
		}
		if !confirmYes(line) {
			return fmt.Errorf("Request canceled")
		}

	case spec.ConfirmID:
		fmt.Fprintf(stderr, "%s %s %s\nWARNING: this action is not recoverable.\nType %q to confirm: ", gerund, noun, confirmTarget(id, scope), id)
		line, err := readLine(stdin)
		fmt.Fprintln(stderr)
		if err != nil {
			return fmt.Errorf("Reading confirmation: %w", err)
		}
		if !confirmIDMatches(line, id) {
			return fmt.Errorf("Identifier did not match — request canceled")
		}
	}

	return nil
}

func confirmTarget(id, scope string) string {
	if scope != "" {
		return fmt.Sprintf("%q in %s", id, scope)
	}
	return fmt.Sprintf("%q", id)
}

func confirmYes(answer string) bool {
	return strings.EqualFold(strings.TrimSpace(answer), "y")
}

func confirmIDMatches(typed, id string) bool {
	return strings.TrimSpace(typed) == id
}

func readLine(stdin io.Reader) (string, error) {
	scanner := bufio.NewScanner(stdin)
	if scanner.Scan() {
		return scanner.Text(), nil
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	return "", fmt.Errorf("no input")
}
