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

// maxEmptyFilePages bounds how many empty pages in a row the files walk tolerates while the server
// still reports more results.
const maxEmptyFilePages = 20

// errListingStalled marks a files walk that stopped advancing: a repeated cursor or page, or
// endless empty pages, which would otherwise make the walk run forever.
var errListingStalled = errors.New("the files listing is not advancing")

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
// every file path of the registry one page at a time, by cursor when the server issues one.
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
	// The first request sends page 0. When the server answers with a nextCursor the walk follows cursors
	// and no longer sends page. A server without cursor signing (or an older one) returns hasMore without
	// a cursor, and the walk then continues with the next page number.
	req := filesPageRequest{}
	seenCursors := map[string]struct{}{}
	prevPage := ""
	emptyPages := 0
	for {
		p, err := c.listFilesPageV3WithRetry(ctx, org, project, registryID, req)
		if err != nil {
			return nil, true, fmt.Errorf("list files of %s: %w", registryRef, err)
		}
		paths := make([]string, len(p.Items))
		for i, f := range p.Items {
			idx.AddFlatFileDigest(f.Path, types.FileDigest{SHA1: f.Sha1, SHA256: f.Sha256})
			paths[i] = f.Path
		}
		if !p.HasMore {
			return idx, true, nil
		}
		// The server says more results exist, so the walk must be advancing. Neither a cursor that came
		// back before, a page identical to the previous one (the server ignored the page number) nor
		// endless empty pages can be followed to the end.
		if len(paths) == 0 {
			if emptyPages++; emptyPages > maxEmptyFilePages {
				return nil, true, fmt.Errorf("list files of %s: %d empty pages in a row: %w",
					registryRef, emptyPages, errListingStalled)
			}
		} else {
			emptyPages = 0
		}
		sig := strings.Join(paths, "\n")
		if len(paths) > 0 && sig == prevPage {
			return nil, true, fmt.Errorf("list files of %s: two pages in a row returned the same files: %w",
				registryRef, errListingStalled)
		}
		prevPage = sig
		switch {
		case p.NextCursor != nil && *p.NextCursor != "":
			if _, dup := seenCursors[*p.NextCursor]; dup {
				return nil, true, fmt.Errorf("list files of %s: the server returned a cursor it already returned: %w",
					registryRef, errListingStalled)
			}
			seenCursors[*p.NextCursor] = struct{}{}
			req = filesPageRequest{cursor: *p.NextCursor}
		case req.cursor != "":
			return nil, true, fmt.Errorf("list files of %s: more results reported after cursor %q but no nextCursor", registryRef, req.cursor)
		default:
			req.page++
		}
	}
}

// filesPageRequest selects one page of the files listing: by cursor when set, by page number otherwise.
type filesPageRequest struct {
	page   int64
	cursor string
}

func (r filesPageRequest) String() string {
	if r.cursor != "" {
		return "cursor page"
	}
	return fmt.Sprintf("page %d", r.page)
}

// listFilesPageV3WithRetry repeats one failed page instead of the whole listing. Once its
// attempts are used up the error carries types.ErrRetriesExhausted so the caller does not
// start the listing over.
func (c *client) listFilesPageV3WithRetry(ctx context.Context, org, project, registryID string, req filesPageRequest) (*ar_v3.ListFilesResponse, error) {
	for attempt := 0; ; attempt++ {
		resp, err := c.listFilesPageV3(ctx, org, project, registryID, req)
		var statusErr *types.StatusError
		switch {
		case err == nil:
			return resp, nil
		case ctx.Err() != nil || (errors.As(err, &statusErr) && types.PermanentStatus(statusErr.StatusCode)):
			return nil, fmt.Errorf("%s: %w", req, err)
		case attempt == len(v3PageBackoff):
			return nil, fmt.Errorf("%s: %w after %d attempts: %w", req, types.ErrRetriesExhausted, attempt+1, err)
		}
		wait := v3PageBackoff[attempt]
		log.Warn().Err(err).Str("request", req.String()).Msgf("Destination file listing failed, retrying in %s", wait)
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("%s: %w", req, ctx.Err())
		case <-time.After(wait):
		}
	}
}

func (c *client) listFilesPageV3(ctx context.Context, org, project, registryID string, req filesPageRequest) (*ar_v3.ListFilesResponse, error) {
	size := int64(v3PageSize)
	params := &ar_v3.ListFilesV3Params{
		AccountIdentifier: c.accountID,
		OrgIdentifier:     optional(org),
		ProjectIdentifier: optional(project),
		RegistryId:        &registryID,
		Size:              &size,
	}
	if req.cursor != "" {
		params.Cursor = &req.cursor
	} else {
		params.Page = &req.page
	}
	resp, err := c.v3Client.ListFilesV3WithResponse(ctx, params)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode() != http2.StatusOK || resp.JSON200 == nil {
		return nil, types.NewStatusError(resp.StatusCode(), "unexpected status %s", resp.Status())
	}
	return resp.JSON200, nil
}
