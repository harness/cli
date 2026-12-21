// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"crypto/rand"
	"encoding/hex"
	"sync"

	"github.com/harness/cli/v3/pkg/client"
	"github.com/harness/cli/v3/pkg/hlog"
)

const requestIDHeader = "X-Request-Id"

// commandRequestID is shared by every coverage call in one command run, so a
// whole upload or wait_until can be found in the server logs with one id.
var commandRequestID = sync.OnceValue(func() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "hcli-unknown"
	}
	id := "hcli-" + hex.EncodeToString(b[:])
	hlog.Info("coverage request id", "request_id", id)
	return id
})

// WithRequestID tags r with the command's X-Request-Id.
func WithRequestID(r client.Request) client.Request {
	headers := make(map[string]string, len(r.Headers)+1)
	for k, v := range r.Headers {
		headers[k] = v
	}
	headers[requestIDHeader] = commandRequestID()
	r.Headers = headers
	return r
}
