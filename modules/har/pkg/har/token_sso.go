// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package har

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/harness/cli/v3/pkg/auth"
	"github.com/harness/cli/v3/pkg/hbase"
)

const (
	pullGateway    = "https://mcp.harness.io/cli"
	pullTokenTTL   = 10 * time.Minute
	pullView       = "artifact_artregistry_view"
	pullDownload   = "artifact_artregistry_downloadartifact"
	pullTokenRoute = "/ng/api/token"
)

var (
	pullScopeID = regexp.MustCompile("^[a-zA-Z0-9_-][a-zA-Z0-9_.-]{0,127}$")
	pullKeyID   = regexp.MustCompile("^[a-zA-Z0-9_@.+-]{1,255}$")
)

// The gateway authenticates the bearer on the registry lookup. Local checks
// only prevent sending credentials from the wrong profile or to a custom host.
func checkPullSession(a *auth.ResolvedAuth, registry string) (time.Time, error) {
	if a == nil || a.AuthType != auth.AuthTypeSSO || !strings.HasPrefix(a.Source, "profile:") ||
		a.PATToken != "" || len(a.Headers) != 0 || a.APIUrl != pullGateway ||
		(a.RegistryURL != "" && strings.TrimSuffix(a.RegistryURL, "/") != hbase.DefaultRegistryURL) ||
		auth.SSOAuthServerURL() != auth.SSOAuthServerBase || auth.SSOClientIDValue() != auth.SSOClientID {
		return time.Time{}, errors.New("scoped pulls require a saved Harness SaaS SSO profile")
	}
	for _, id := range []string{a.AccountID, a.OrgID, a.ProjectID, registry} {
		if !pullScopeID.MatchString(id) || strings.Contains(id, "..") {
			return time.Time{}, errors.New("expected an account, organization, project and registry identifier")
		}
	}
	if err := auth.CheckAndUpdateAccessToken(a, time.Now()); err != nil {
		return time.Time{}, errors.New("SSO refresh failed, sign in again with harness auth login --sso")
	}
	if auth.TokenType(a.SSOToken) != auth.TokenKindJWT {
		return time.Time{}, errors.New("expected an SSO access token")
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.Split(a.SSOToken, ".")[1])
	var claims struct {
		Account       string `json:"account_id"`
		EmailVerified bool   `json:"email_verified"`
		Email         string `json:"email"`
		Issuer        string `json:"iss"`
		Client        string `json:"azp"`
		Type          string `json:"typ"`
		Expires       int64  `json:"exp"`
	}
	if err != nil || json.Unmarshal(payload, &claims) != nil || claims.Account != a.AccountID ||
		claims.Issuer != auth.SSOAuthServerBase+"/idp/realms/HarnessIDP" || claims.Client != auth.SSOClientID ||
		claims.Type != "Bearer" || !claims.EmailVerified || claims.Email == "" ||
		(a.Email != "" && !strings.EqualFold(claims.Email, a.Email)) {
		return time.Time{}, errors.New("unexpected SSO user, account, issuer or client")
	}
	return time.Unix(claims.Expires, 0), nil
}

type pullIssuer struct {
	client   http.Client
	session  auth.ResolvedAuth
	id       string
	registry string
	start    int64
	end      int64
}

// Separate control-plane transport. Never follow a redirect, retry issuance,
// or return an HTTP error body, raw request URL or credential in diagnostics.
func (i *pullIssuer) request(ctx context.Context, stage, method, route string, q url.Values, body, dst any) error {
	if q == nil {
		q = make(url.Values)
	}
	q.Set("accountIdentifier", i.session.AccountID)
	q.Set("routingId", i.session.AccountID)
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("%s: cannot encode request", stage)
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, pullGateway+route+"?"+q.Encode(), reader)
	if err != nil {
		return fmt.Errorf("%s: invalid request", stage)
	}
	i.session.SetAuthHeader(req)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Accept-Encoding", "identity")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := i.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%s: transport failed", stage)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return fmt.Errorf("%s: HTTP %d", stage, resp.StatusCode)
	}
	const maxBytes = 2 << 20
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	var envelope struct {
		Status json.RawMessage
		Data   json.RawMessage
	}
	if err != nil || len(b) > maxBytes || json.Unmarshal(b, &envelope) != nil ||
		(len(envelope.Status) != 0 && string(envelope.Status) != `"SUCCESS"`) || json.Unmarshal(envelope.Data, dst) != nil {
		return fmt.Errorf("%s: invalid response", stage)
	}
	return nil
}

type pullTokenRecord struct {
	Token struct {
		Identifier, Name, AccountIdentifier, APIKeyType, TokenMode string
		APIKeyIdentifier, ParentIdentifier                        string
		ValidFrom                                                 int64
		ValidTo, Valid, Disabled, ScopedResourcePermissions        json.RawMessage
	}
	ExpiryAt json.RawMessage
}

// Establish the token's identity before checking permissions. A token with
// matching identity but bad permissions must still be revoked.
func (i *pullIssuer) lookup(ctx context.Context, active bool) (*pullTokenRecord, error) {
	q := url.Values{"identifiers": {i.id}, "apiKeyType": {"SCOPED_TOKEN"}, "pageSize": {"2"}}
	if active {
		q.Set("includeOnlyActiveTokens", "true")
	}
	var data struct {
		TotalItems int
		Content    []pullTokenRecord
	}
	if err := i.request(ctx, "scoped token lookup", http.MethodGet, pullTokenRoute+"/aggregate", q, nil, &data); err != nil {
		return nil, err
	}
	if data.TotalItems != 1 || len(data.Content) != 1 {
		return nil, errors.New("scoped token lookup did not return a unique record")
	}
	t := data.Content[0].Token
	if t.Identifier != i.id || t.Name != i.id || t.AccountIdentifier != i.session.AccountID ||
		t.APIKeyType != "SCOPED_TOKEN" || t.ValidFrom != i.start ||
		!pullKeyID.MatchString(t.APIKeyIdentifier) || !pullKeyID.MatchString(t.ParentIdentifier) ||
		(!active && t.TokenMode != "PERSISTENT") {
		return nil, errors.New("could not confirm scoped token identity")
	}
	return &data.Content[0], nil
}

func (i *pullIssuer) verify(r *pullTokenRecord) error {
	t := r.Token
	minExpiry := time.Now().Add(30 * time.Second).UnixMilli()
	validExpiry := func(raw json.RawMessage) bool {
		var end int64
		return json.Unmarshal(raw, &end) == nil && end > minExpiry && end <= i.end
	}
	if t.TokenMode != "PERSISTENT" || string(t.Valid) != "true" ||
		(len(t.Disabled) != 0 && string(t.Disabled) != "false") || t.ValidFrom > time.Now().UnixMilli() ||
		!validExpiry(t.ValidTo) || (len(r.ExpiryAt) > 0 && string(r.ExpiryAt) != "null" && !validExpiry(r.ExpiryAt)) {
		return errors.New("could not verify an active scoped token with a maximum ten-minute lifetime")
	}
	var rules []struct {
		ResourceType, OrgIdentifier, ProjectIdentifier string
		ResourceIdentifiers, Permissions               []string
	}
	decoder := json.NewDecoder(bytes.NewReader(t.ScopedResourcePermissions))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&rules) != nil || len(rules) != 1 {
		return errors.New("expected exactly one registry scope")
	}
	rule := rules[0]
	ids, perms := rule.ResourceIdentifiers, rule.Permissions
	if rule.ResourceType != "ARTIFACT_REGISTRY" || rule.OrgIdentifier != i.session.OrgID ||
		rule.ProjectIdentifier != i.session.ProjectID || len(ids) != 1 || ids[0] != i.registry || len(perms) != 2 ||
		!((perms[0] == pullView && perms[1] == pullDownload) || (perms[0] == pullDownload && perms[1] == pullView)) {
		return errors.New("scoped token does not grant exactly the requested registry view and download permissions")
	}
	return nil
}

func (i *pullIssuer) revoke(ctx context.Context, record *pullTokenRecord) error {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if record == nil {
		// The server may have accepted a POST even if its response was lost.
		var err error
		record, err = i.lookup(cleanup, false)
		if err != nil {
			return err
		}
	}
	q := url.Values{
		"apiKeyType":       {"SCOPED_TOKEN"},
		"apiKeyIdentifier": {record.Token.APIKeyIdentifier},
		"parentIdentifier": {record.Token.ParentIdentifier},
	}
	var removed bool
	if err := i.request(cleanup, "scoped token revocation", http.MethodDelete, pullTokenRoute+"/"+i.id, q, nil, &removed); err != nil {
		return err
	}
	if !removed {
		return errors.New("scoped token revocation was not confirmed")
	}
	return nil
}

// withSSOPullToken lends one short-lived scoped token to a single Generic
// package download. The callback must not cache or print it.
func withSSOPullToken(ctx context.Context, a *auth.ResolvedAuth, registry string, transport http.RoundTripper, use func(token string) error) (err error) {
	if use == nil {
		return errors.New("scoped pull requires a download operation")
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	expires, err := checkPullSession(a, registry)
	if err != nil {
		return err
	}
	i := pullIssuer{
		session: *a, registry: registry,
		client: http.Client{Transport: transport, Timeout: 25 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
	route := "/har/api/v1/registry/" + scopePath(a.AccountID, a.OrgID, a.ProjectID) + "/" + registry + "/+"
	var reg struct{ Identifier, PackageType string }
	if err := i.request(ctx, "registry lookup", http.MethodGet, route, nil, nil, &reg); err != nil {
		return err
	}
	if reg.Identifier != registry || reg.PackageType != "GENERIC" {
		return errors.New("expected the requested Generic registry")
	}
	start := time.Now()
	if expires.Before(start.Add(pullTokenTTL + 2*time.Minute)) {
		return errors.New("less than 12 minutes of SSO validity remain, run harness auth sso_refresh before pulling")
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var nonce [10]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return errors.New("could not generate a scoped token identifier")
	}
	i.id = "har_cli_" + hex.EncodeToString(nonce[:])
	i.start, i.end = start.UnixMilli(), start.Add(pullTokenTTL).UnixMilli()
	request := map[string]any{
		"identifier": i.id, "name": i.id, "accountIdentifier": a.AccountID,
		"apiKeyType": "SCOPED_TOKEN", "tokenMode": "PERSISTENT",
		"validFrom": i.start, "validTo": i.end, "tags": map[string]string{},
		"scopedResourcePermissions": []map[string]any{{
			"resourceType": "ARTIFACT_REGISTRY", "orgIdentifier": a.OrgID, "projectIdentifier": a.ProjectID,
			"resourceIdentifiers": []string{registry}, "permissions": []string{pullView, pullDownload},
		}},
	}
	var record *pullTokenRecord
	defer func() {
		if failure := i.revoke(ctx, record); failure != nil {
			err = errors.Join(err, fmt.Errorf("%w. Check scoped token %s in Harness and remove it if present", failure, i.id))
		}
	}()
	var token string
	if err := i.request(ctx, "scoped token creation", http.MethodPost, pullTokenRoute, nil, request, &token); err != nil {
		return err
	}
	if auth.TokenType(token) != auth.TokenKindST || auth.ValidatePATFormat(token) != nil || auth.AccountIDFromToken(token) != a.AccountID {
		return errors.New("issuance did not return a scoped token for the selected account")
	}
	record, err = i.lookup(ctx, true)
	if err != nil {
		return err
	}
	if err := i.verify(record); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := use(token); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("scoped artifact download failed")
	}
	return ctx.Err()
}
