// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package upload

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPutReportBytes_TransportErrorOmitsPresignedURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	location := srv.URL + "/blob?X-Signature=secret-signature"
	srv.Close() // connection refused: net/http reports a *url.Error that embeds the URL

	err := putReportBytes(context.Background(), location, []byte("data"))
	if err == nil {
		t.Fatal("putReportBytes() expected a transport error")
	}
	for _, leaked := range []string{"secret-signature", "X-Signature", srv.URL} {
		if strings.Contains(err.Error(), leaked) {
			t.Errorf("error leaks the presigned URL (%q): %v", leaked, err)
		}
	}
}
