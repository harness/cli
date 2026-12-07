package har

import (
	"context"
	"fmt"
	http2 "net/http"
	"strings"
	"sync"

	"github.com/rs/zerolog/log"

	"github.com/harness/cli/modules/har/pkg/har/genapi/ar_v3"
	"github.com/harness/cli/modules/har/pkg/har/migrate/types"
)

const v3PageSize = 100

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
// every file path of the registry in numbered pages that can be read in parallel.
// ok is false when the registry is not a Maven registry or cannot be resolved, and the
// caller then builds the index the per-package way.
func (c *client) buildMavenIndexV3(ctx context.Context, registryRef string, concurrency int) (idx *types.ExistingIndex, ok bool, err error) {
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

	limit := concurrency
	if limit <= 0 {
		limit = 4
	}
	idx = types.NewExistingIndex()
	batch := limit * 4
	for page := int64(0); ; page += int64(batch) {
		pages := make([]*ar_v3.ListFilesResponse, batch)
		errs := make([]error, batch)
		var wg sync.WaitGroup
		sem := make(chan struct{}, limit)
		for i := range pages {
			wg.Add(1)
			sem <- struct{}{}
			go func() {
				defer wg.Done()
				defer func() { <-sem }()
				pages[i], errs[i] = c.listFilesPageV3(ctx, org, project, registryID, page+int64(i))
			}()
		}
		wg.Wait()
		more := true
		for i, p := range pages {
			if errs[i] != nil {
				return nil, true, fmt.Errorf("list files of %s, page %d: %w", registryRef, page+int64(i), errs[i])
			}
			for _, f := range p.Items {
				idx.AddFlatFileDigest(f.Path, types.FileDigest{SHA1: f.Sha1, SHA256: f.Sha256})
			}
			more = more && p.HasMore
		}
		if !more {
			return idx, true, nil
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
		return nil, fmt.Errorf("unexpected status %s", resp.Status())
	}
	return resp.JSON200, nil
}
