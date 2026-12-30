// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package vibeapps

import (
	"fmt"
	"os"

	"github.com/harness/cli/v3/pkg/client"
	"github.com/harness/cli/v3/pkg/cmdctx"
)

const resolveVibeSpaceFlagFn = "resolve_vibe_space"

type vibeSpace struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

func resolveVibeSpace(ctx *cmdctx.Ctx, raw string) (*cmdctx.FlagResolveResult, error) {
	if raw != "auto" {
		return &cmdctx.FlagResolveResult{Value: raw}, nil
	}

	spaceID, err := linkedVibeSpaceID()
	if err != nil {
		return nil, err
	}
	if spaceID == "" {
		space, err := lookupVibeSpace(ctx)
		if err != nil {
			return nil, err
		}
		spaceID = space.ID
	}
	fmt.Fprintf(os.Stderr, "using space `%s`\n", spaceID)
	return &cmdctx.FlagResolveResult{Value: spaceID}, nil
}

func linkedVibeSpaceID() (string, error) {
	root, err := gitProjectRoot()
	if err != nil {
		return "", nil
	}
	link, err := loadVibeappLink(root)
	if err != nil || link == nil {
		return "", err
	}
	return link.SpaceID, nil
}

// lookupVibeSpace finds the account's Vibe space: the oldest one, so every
// org/project scope of the profile resolves to the same space.
func lookupVibeSpace(ctx *cmdctx.Ctx) (*vibeSpace, error) {
	query := map[string]string{
		"sortBy": "createdAt",
		"order":  "asc",
		"size":   "1",
	}

	apiClient := client.New(ctx)
	apiClient.NoAccountID = true
	raw, _, err := apiClient.Get(spacePath(""), query)
	if err != nil {
		return nil, fmt.Errorf("looking up Vibe space: %w", decodeVibeError(err))
	}
	var page struct {
		Content []vibeSpace `json:"content"`
	}
	if err := decodeInto(raw, &page); err != nil {
		return nil, fmt.Errorf("parsing Vibe space lookup response: %w", err)
	}
	if len(page.Content) == 0 || page.Content[0].ID == "" {
		return nil, fmt.Errorf("no Vibe space found in account %q; create a space in the Vibe UI", ctx.Auth.AccountID)
	}
	space := &page.Content[0]
	if space.Status != "ACTIVE" {
		fmt.Fprintf(os.Stderr, "warning: Vibe space %s has status %s; app onboarding and deployments require an ACTIVE space\n", space.ID, space.Status)
	}
	return space, nil
}
