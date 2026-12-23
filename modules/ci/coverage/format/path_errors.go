// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package format

import (
	"errors"
	"fmt"
	"strings"
)

type ambiguousPathsError struct {
	raw        string
	candidates []string
}

func (e *ambiguousPathsError) Error() string {
	return fmt.Sprintf("coverage path %q matches multiple repository files: %s", e.raw, strings.Join(e.candidates, ", "))
}

func ambiguousPathError(raw string, candidates []string) error {
	return &ambiguousPathsError{raw: raw, candidates: append([]string(nil), candidates...)}
}

// JoinPathErrors combines path failures from one report so --patch
// names every unresolved or ambiguous file instead of stopping at the first.
func JoinPathErrors(errs []error) error {
	if len(errs) == 0 {
		return nil
	}
	if len(errs) == 1 {
		return errs[0]
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d coverage paths could not be resolved:", len(errs))
	for _, err := range errs {
		b.WriteByte('\n')
		b.WriteString(err.Error())
	}
	return errors.New(b.String())
}

// AppendPathError records err once per raw coverage path.
func AppendPathError(errs []error, seen map[string]struct{}, raw string, err error) []error {
	if err == nil {
		return errs
	}
	if _, ok := seen[raw]; ok {
		return errs
	}
	if seen != nil {
		seen[raw] = struct{}{}
	}
	return append(errs, err)
}

func isAmbiguousPath(err error) bool {
	var ambiguous *ambiguousPathsError
	return errors.As(err, &ambiguous)
}
