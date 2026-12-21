// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"regexp"
	"testing"

	"github.com/harness/cli/v3/pkg/client"
)

func TestWithRequestID(t *testing.T) {
	in := client.Request{Method: "GET", Path: "/x", Headers: map[string]string{"X-Other": "1"}}
	a := WithRequestID(in)
	b := WithRequestID(client.Request{Method: "POST", Path: "/y"})

	if !regexp.MustCompile(`^hcli-[0-9a-f]{8}$`).MatchString(a.Headers[requestIDHeader]) {
		t.Fatalf("bad id %q", a.Headers[requestIDHeader])
	}
	if a.Headers[requestIDHeader] != b.Headers[requestIDHeader] {
		t.Fatalf("id changed within one run: %q vs %q", a.Headers[requestIDHeader], b.Headers[requestIDHeader])
	}
	if a.Headers["X-Other"] != "1" || len(in.Headers) != 1 {
		t.Fatalf("caller headers not preserved or mutated: in=%v out=%v", in.Headers, a.Headers)
	}
}
