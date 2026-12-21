// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package iacm

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/cmdctx"
)

type recordedRequest struct {
	method string
	path   string
	header http.Header
	body   map[string]any
}

func serveStateAPI(t *testing.T) (*auth.ResolvedAuth, *[]recordedRequest) {
	t.Helper()
	var requests []recordedRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		rec := recordedRequest{method: r.Method, path: r.URL.Path, header: r.Header}
		if len(raw) > 0 {
			require.NoError(t, json.Unmarshal(raw, &rec.body))
		}
		requests = append(requests, rec)
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			_, _ = w.Write([]byte(`{"pipeline_identifier":"state","pipeline_execution_id":"exec1","pipeline_execution_url":"h/exec1"}`))
			return
		}
		_, _ = w.Write([]byte(`{"resources":[{"type":"aws_instance","name":"web","module":"root","mode":"managed"}]}`))
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { rememberedStateWorkspace = "" })

	return &auth.ResolvedAuth{
		APIUrl:    server.URL,
		AccountID: "acct",
		OrgID:     "org",
		ProjectID: "proj",
		AuthType:  auth.AuthTypePAT,
		PATToken:  "pat.acct.id.secret",
	}, &requests
}

func TestStateHandlersSendOperationBodies(t *testing.T) {
	cases := []struct {
		name      string
		handler   func(*cmdctx.Ctx) error
		flags     map[string]any
		wantType  string
		wantValue map[string]any
	}{
		{
			name:      "move",
			handler:   updateStateMoveHandler,
			flags:     map[string]any{"source": "aws_instance.web", "destination": "aws_instance.app"},
			wantType:  "mv",
			wantValue: map[string]any{"source": "aws_instance.web", "destination": "aws_instance.app"},
		},
		{
			name:      "remove",
			handler:   deleteStateHandler,
			flags:     map[string]any{"address": []string{"aws_instance.web", "aws_instance.db"}},
			wantType:  "rm",
			wantValue: map[string]any{"addresses": []any{"aws_instance.web", "aws_instance.db"}},
		},
		{
			name:      "import",
			handler:   createStateHandler,
			flags:     map[string]any{"address": "aws_instance.web", "resource-id": "i-123"},
			wantType:  "import",
			wantValue: map[string]any{"address": "aws_instance.web", "resource_id": "i-123"},
		},
		{
			name:    "replace provider",
			handler: updateStateReplaceProviderHandler,
			flags: map[string]any{
				"from": "registry.terraform.io/hashicorp/aws",
				"to":   "registry.opentofu.org/hashicorp/aws",
			},
			wantType: "replace_provider",
			wantValue: map[string]any{
				"from": "registry.terraform.io/hashicorp/aws",
				"to":   "registry.opentofu.org/hashicorp/aws",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, requests := serveStateAPI(t)
			flags := map[string]any{"workspace": "ws", "force": true}
			for k, v := range tc.flags {
				flags[k] = v
			}

			err := tc.handler(&cmdctx.Ctx{Auth: a, FlagValues: flags})

			require.NoError(t, err)
			posts := 0
			for _, req := range *requests {
				if req.method != http.MethodPost {
					continue
				}
				posts++
				assert.Equal(t, "/gateway/iacm/api/orgs/org/projects/proj/workspaces/ws/state-operations", req.path)
				assert.Equal(t, map[string]any{
					"operation": map[string]any{"type": tc.wantType, "value": tc.wantValue},
				}, req.body)
			}
			assert.Equal(t, 1, posts)
		})
	}
}

func TestStateRequestsUseSSOBearerToken(t *testing.T) {
	a, requests := serveStateAPI(t)
	a.AuthType = auth.AuthTypeSSO
	a.SSOToken = "sso-token"
	a.PATToken = ""

	_, err := loadStateEntries(&cmdctx.Ctx{Auth: a, FlagValues: map[string]any{"workspace": "ws"}})

	require.NoError(t, err)
	require.Len(t, *requests, 1)
	assert.Equal(t, "Bearer sso-token", (*requests)[0].header.Get("Authorization"))
	assert.Empty(t, (*requests)[0].header.Get("x-api-key"))
	assert.Equal(t, "acct", (*requests)[0].header.Get("Harness-Account"))
}
