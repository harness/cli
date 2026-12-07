package har

import (
	"context"
	"errors"
	"fmt"
	http2 "net/http"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/harness/cli/modules/har/pkg/har/genapi/ar_v3"
	"github.com/harness/cli/modules/har/pkg/har/migrate/types"
)

const v3PageSize = 100

var v3PageBackoff = []time.Duration{2 * time.Second, 5 * time.Second}

// splitRegistryRef splits "<account>[/<org>[/<project>]]/<registry>".
func splitRegistryRef(ref string) (org, project, registry string, ok bool) {
	parts := strings.Split(strings.Trim(ref, "/"), "/")
	switch len(parts) {
	case 2:
		return "", "", parts[1], true
	case 3:
		return parts[1], "", parts[2], true
	case 4:
		return parts[1], parts[2], parts[3], true
	}
	return "", "", "", false
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// buildMavenIndexV3 indexes a Maven registry from the v3 files listing, which returns
// every file path of the registry in numbered pages, read one at a time.
// ok is false when the registry is not a Maven registry or cannot be resolved, and the
// caller then builds the index the per-package way.
func (c *client) buildMavenIndexV3(ctx context.Context, registryRef string) (idx *types.ExistingIndex, ok bool, err error) {
	org, project, name, valid := splitRegistryRef(registryRef)
	if !valid || c.v3Client == nil {
		return nil, false, nil
	}
	resp, err := c.v3Client.ListRegistriesV3WithResponse(ctx, &ar_v3.ListRegistriesV3Params{
		AccountIdentifier: c.accountID,
		OrgIdentifier:     optional(org),
		ProjectIdentifier: optional(project),
		SearchTerm:        &name,
	})
	if err != nil || resp.JSON200 == nil {
		log.Warn().Err(err).Str("registry", registryRef).Msg("Could not resolve destination registry through the v3 API; indexing per package")
		return nil, false, nil
	}
	registryID := ""
	for _, r := range resp.JSON200.Items {
		if r.Name == name {
			if string(r.PackageType) != "MAVEN" {
				return nil, false, nil
			}
			registryID = r.Id.String()
		}
	}
	if registryID == "" {
		return nil, false, nil
	}

	idx = types.NewExistingIndex()
	for page := int64(0); ; page++ {
		p, err := c.listFilesPageV3WithRetry(ctx, org, project, registryID, page)
		if err != nil {
			return nil, true, fmt.Errorf("list files of %s: %w", registryRef, err)
		}
		for _, f := range p.Items {
			idx.AddFlatFileDigest(f.Path, types.FileDigest{SHA1: f.Sha1, SHA256: f.Sha256})
		}
		if !p.HasMore {
			return idx, true, nil
		}
	}
}

// listFilesPageV3WithRetry repeats one failed page instead of the whole listing. Once its
// attempts are used up the error carries types.ErrRetriesExhausted so the caller does not
// start the listing over.
func (c *client) listFilesPageV3WithRetry(ctx context.Context, org, project, registryID string, page int64) (*ar_v3.ListFilesResponse, error) {
	for attempt := 0; ; attempt++ {
		resp, err := c.listFilesPageV3(ctx, org, project, registryID, page)
		var statusErr *types.StatusError
		switch {
		case err == nil:
			return resp, nil
		case ctx.Err() != nil || (errors.As(err, &statusErr) && types.PermanentStatus(statusErr.StatusCode)):
			return nil, fmt.Errorf("page %d: %w", page, err)
		case attempt == len(v3PageBackoff):
			return nil, fmt.Errorf("page %d: %w after %d attempts: %w", page, types.ErrRetriesExhausted, attempt+1, err)
		}
		wait := v3PageBackoff[attempt]
		log.Warn().Err(err).Int64("page", page).Msgf("Destination file listing failed, retrying in %s", wait)
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("page %d: %w", page, ctx.Err())
		case <-time.After(wait):
		}
	}
}

func (c *client) listFilesPageV3(ctx context.Context, org, project, registryID string, page int64) (*ar_v3.ListFilesResponse, error) {
	size := int64(v3PageSize)
	resp, err := c.v3Client.ListFilesV3WithResponse(ctx, &ar_v3.ListFilesV3Params{
		AccountIdentifier: c.accountID,
		OrgIdentifier:     optional(org),
		ProjectIdentifier: optional(project),
		RegistryId:        &registryID,
		Page:              &page,
		Size:              &size,
	})
	if err != nil {
		return nil, err
	}
	if resp.StatusCode() != http2.StatusOK || resp.JSON200 == nil {
		return nil, types.NewStatusError(resp.StatusCode(), "unexpected status %s", resp.Status())
	}
	return resp.JSON200, nil
}
