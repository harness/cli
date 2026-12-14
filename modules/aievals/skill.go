// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package aievals

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/registry"
)

//go:embed skill/SKILL.md
var skillText string

const skillFileName = "SKILL.md"

// SkillSourcePath is the canonical skill file consumed by the CLI and UI
// generator. Keeping the source coordinate here lets this slice stand alone.
const SkillSourcePath = "modules/aievals/skill/SKILL.md"

// ModuleInit registers AI Evals workflows.
func ModuleInit(reg registry.ModuleRegistrar) {
	reg.RegisterWorkflow("setup", setupWorkflow)
	reg.RegisterWorkflow("register_agent", registerAgentWorkflow)
	reg.RegisterWorkflow("get_agent_trace", getAgentTraceWorkflow)
}

func setupWorkflow(ctx *cmdctx.Ctx) error {
	if ctx.Id != "" {
		return fmt.Errorf("the AI Evals skill does not accept an ID; use --repo or --skill-dir")
	}
	repo := cmdctx.GetString(ctx.FlagValues, "repo")
	if repo == "" {
		wd, err := os.Getwd()
		if err != nil {
			return err
		}
		repo = wd
	}
	_, err := PlaceSkill(repo, cmdctx.GetString(ctx.FlagValues, "skill-dir"), os.Stdout)
	return err
}

// SkillText is the versioned static skill embedded in this package.
func SkillText() string {
	return skillText
}

// PlaceSkill writes the skill to an explicit path, a detected coding-agent
// directory under repo, or stdout when neither exists. It never prompts.
func PlaceSkill(repo, explicit string, stdout io.Writer) (string, error) {
	if stdout == nil {
		stdout = os.Stdout
	}
	if explicit != "" {
		return writeSkill(explicit)
	}
	if dest, ok := detectSkillDir(repo); ok {
		return writeSkill(dest)
	}
	if _, err := fmt.Fprint(stdout, skillText); err != nil {
		return "", err
	}
	return "", nil
}

func detectSkillDir(repo string) (string, bool) {
	if repo == "" {
		return "", false
	}
	repo, err := filepath.Abs(repo)
	if err != nil {
		return "", false
	}
	for _, dir := range []string{".cursor", ".claude"} {
		agentDir := filepath.Join(repo, dir)
		info, err := os.Lstat(agentDir)
		if err != nil || !info.IsDir() {
			continue
		}
		dest := filepath.Join(agentDir, "skills", "aievals", skillFileName)
		if !safeDetectedSkillPath(repo, dest) {
			continue
		}
		return dest, true
	}
	return "", false
}

func writeSkill(dest string) (string, error) {
	path := dest
	if filepath.Base(dest) != skillFileName {
		path = filepath.Join(dest, skillFileName)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	if err := writeSkillAtomic(path, []byte(skillText)); err != nil {
		return "", err
	}
	return path, nil
}

func safeDetectedSkillPath(repo, dest string) bool {
	root, err := filepath.Abs(repo)
	if err != nil {
		return false
	}
	absolute, err := filepath.Abs(dest)
	if err != nil {
		return false
	}
	relative, err := filepath.Rel(root, absolute)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return false
	}
	current := root
	for _, part := range strings.Split(relative, string(filepath.Separator)) {
		if part == "" || part == "." {
			continue
		}
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return false
		}
	}
	return true
}

func writeSkillAtomic(path string, data []byte) error {
	return writeSkillAtomicWithLink(path, data, os.Link)
}

func writeSkillAtomicWithLink(path string, data []byte, link func(string, string) error) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if identical, err := existingSkillMatches(path, data); err != nil {
		return err
	} else if identical {
		return nil
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".aievals-skill-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	// The installed skill is public guidance, not a credential-bearing runner file.
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	for attempt := 0; attempt < 3; attempt++ {
		// The temporary file is in the same directory, so linking publishes it without replacing a concurrent destination.
		linkErr := link(tmpName, path)
		if linkErr == nil {
			return nil
		}
		if !errors.Is(linkErr, os.ErrExist) {
			if !errors.Is(linkErr, errors.ErrUnsupported) {
				return linkErr
			}
			created, err := createSkillExclusive(path, data)
			if err != nil {
				return err
			}
			if created {
				return nil
			}
		}
		if identical, err := existingSkillMatches(path, data); err != nil {
			return err
		} else if identical {
			return nil
		}
	}
	return fmt.Errorf("skill destination %q kept changing while publishing; refusing to overwrite", path)
}

type exclusiveSkillFile interface {
	io.WriteCloser
	Chmod(os.FileMode) error
}

// createSkillExclusive preserves no-overwrite behavior where hard links are unsupported.
// Unlike link publication, readers may see partial content while it writes.
func createSkillExclusive(path string, data []byte) (bool, error) {
	return createSkillExclusiveWithOpen(path, data, func(path string, flags int, mode os.FileMode) (exclusiveSkillFile, error) {
		return os.OpenFile(path, flags, mode)
	})
}

func createSkillExclusiveWithOpen(path string, data []byte, open func(string, int, os.FileMode) (exclusiveSkillFile, error)) (created bool, err error) {
	file, err := open(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() {
		if closeErr := file.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			// Exclusive creation owns the opened file, not a path another writer can replace.
			// Never unlink here: even a final identity check would race with replacement.
			err = fmt.Errorf("skill write failed: %w; %q may be incomplete; inspect and back it up before removing it and retrying", err, path)
		}
	}()
	n, err := file.Write(data)
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	if err == nil {
		err = file.Chmod(0o644)
	}
	return true, err
}

func existingSkillMatches(path string, data []byte) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return false, fmt.Errorf("skill destination %q is a symlink; refusing to overwrite", path)
	}
	if !info.Mode().IsRegular() {
		return false, fmt.Errorf("skill destination %q is not a regular file; refusing to overwrite", path)
	}
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer file.Close()
	openedInfo, err := file.Stat()
	if err != nil {
		return false, err
	}
	currentInfo, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if currentInfo.Mode()&os.ModeSymlink != 0 {
		return false, fmt.Errorf("skill destination %q changed to a symlink; refusing to overwrite", path)
	}
	if !currentInfo.Mode().IsRegular() || !os.SameFile(openedInfo, currentInfo) {
		return false, fmt.Errorf("skill destination %q changed while checking; refusing to overwrite", path)
	}
	current, err := io.ReadAll(file)
	if err != nil {
		return false, err
	}
	if !bytes.Equal(current, data) {
		return false, fmt.Errorf("skill destination %q already exists with different content; refusing to overwrite", path)
	}
	return true, nil
}
