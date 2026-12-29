// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package vibeapps

import "strings"

func stripANSI(value string) string {
	if !strings.ContainsRune(value, '\x1b') {
		return value
	}
	var out strings.Builder
	out.Grow(len(value))
	for i := 0; i < len(value); {
		if value[i] != '\x1b' {
			out.WriteByte(value[i])
			i++
			continue
		}
		end := ansiSequenceEnd(value, i)
		if end == i {
			out.WriteByte(value[i])
			i++
		} else {
			i = end
		}
	}
	return out.String()
}

func ansiSequenceEnd(value string, start int) int {
	if start+1 >= len(value) {
		return start
	}
	switch value[start+1] {
	case '[':
		for i := start + 2; i < len(value); i++ {
			if value[i] >= 0x40 && value[i] <= 0x7e {
				return i + 1
			}
		}
	case ']':
		return ansiStringEnd(value, start, true)
	case 'P', 'X', '^', '_':
		return ansiStringEnd(value, start, false)
	default:
		if value[start+1] >= 0x40 && value[start+1] <= 0x5f {
			return start + 2
		}
	}
	return start
}

func ansiStringEnd(value string, start int, bellTerminated bool) int {
	for i := start + 2; i < len(value); i++ {
		if bellTerminated && value[i] == '\a' {
			return i + 1
		}
		if value[i] == '\x1b' && i+1 < len(value) && value[i+1] == '\\' {
			return i + 2
		}
	}
	return start
}
