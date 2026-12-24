// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package repopath

import (
	"errors"
	"fmt"
	"strings"
)

// AmbiguousError is a coverage path that matches more than one tracked file.
type AmbiguousError struct {
	Raw        string
	Candidates []string
}

func (e *AmbiguousError) Error() string {
	return fmt.Sprintf("coverage path %q matches multiple repository files: %s", e.Raw, strings.Join(e.Candidates, ", "))
}

func ambiguousPathError(raw string, candidates []string) error {
	return &AmbiguousError{Raw: raw, Candidates: append([]string(nil), candidates...)}
}

// JoinErrors combines path failures from one report so --patch
// names every unresolved or ambiguous file instead of stopping at the first.
func JoinErrors(errs []error) error {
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

// AppendError records err once per distinct message. A raw path read under two
// hints can fail twice with different candidates; both are kept, so a caller
// that drops one by type still sees the other.
func AppendError(errs []error, seen map[string]struct{}, err error) []error {
	if err == nil {
		return errs
	}
	key := err.Error()
	if _, ok := seen[key]; ok {
		return errs
	}
	if seen != nil {
		seen[key] = struct{}{}
	}
	return append(errs, err)
}

func isAmbiguousPath(err error) bool {
	var ambiguous *AmbiguousError
	return errors.As(err, &ambiguous)
}
