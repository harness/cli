// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package vibeapps

import (
	"fmt"
	"io"
	"strings"

	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/format"
)

func writeVibeLabeledValues(w io.Writer, values []format.LabeledValue) {
	present := make([]format.LabeledValue, 0, len(values))
	for _, value := range values {
		if strings.TrimSpace(value.Value) != "" {
			present = append(present, value)
		}
	}
	format.WriteLabeledValues(w, present)
}

func formatVibeSpaceDetail(w io.Writer, d cmdctx.DataAccessor) error {
	objects := d.GetSlice("it.harnessObjects")
	writeVibeLabeledValues(w, []format.LabeledValue{
		{Label: "ID", Value: d.GetString("it.id")},
		{Label: "Status", Value: d.GetString("it.status")},
		{Label: "Scope", Value: d.GetString(`it.scope.level ?? ""`)},
		{Label: "Account", Value: d.GetString(`it.account.identifier ?? ""`)},
		{Label: "Org", Value: d.GetString(`it.organization.identifier ?? ""`)},
		{Label: "Project", Value: d.GetString(`it.project.identifier ?? ""`)},
		{Label: "Harness Objects", Value: fmt.Sprintf("%d", len(objects))},
		{Label: "Created By", Value: d.GetString(`it.createdBy ?? ""`)},
		{Label: "Created", Value: d.GetString("it.createdAt")},
		{Label: "Updated By", Value: d.GetString(`it.updatedBy ?? ""`)},
		{Label: "Updated", Value: d.GetString("it.updatedAt")},
	})
	for _, raw := range objects {
		object := asMap(raw)
		parts := make([]string, 0, 4)
		for _, key := range []string{"entityType", "identifier", "purpose", "scope"} {
			if value, _ := object[key].(string); value != "" {
				parts = append(parts, value)
			}
		}
		if len(parts) > 0 {
			fmt.Fprintf(w, "  %s\n", strings.Join(parts, " | "))
		}
		if url, _ := object["url"].(string); url != "" {
			fmt.Fprintf(w, "    URL: %s\n", url)
		}
	}
	return nil
}

func formatVibeAppDetail(w io.Writer, d cmdctx.DataAccessor) error {
	writeVibeLabeledValues(w, []format.LabeledValue{
		{Label: "ID", Value: d.GetString("it.id")},
		{Label: "Space ID", Value: d.GetString(`it.spaceId ?? ""`)},
		{Label: "Identifier", Value: d.GetString("it.identifier")},
		{Label: "Name", Value: d.GetString("it.name")},
		{Label: "Description", Value: d.GetString(`it.description ?? ""`)},
		{Label: "Status", Value: d.GetString("it.status")},
		{Label: "Size", Value: d.GetString(`it.size ?? ""`)},
		{Label: "Expires At", Value: d.GetString(`it.expiresAt ?? ""`)},
		{Label: "Preview URL", Value: d.GetString(`it.previewUrl ?? ""`)},
		{Label: "Production URL", Value: d.GetString(`it.productionUrl ?? ""`)},
		{Label: "Repository URL", Value: d.GetString(`it.repositoryUrl ?? ""`)},
		{Label: "Source ID", Value: d.GetString(`it.source.id ?? ""`)},
		{Label: "Source Repository URL", Value: d.GetString(`it.source.repositoryUrl ?? ""`)},
		{Label: "Source Branch", Value: d.GetString(`it.source.branch ?? ""`)},
		{Label: "Source Origin", Value: d.GetString(`it.source.origin ?? ""`)},
		{Label: "Latest Version", Value: d.GetString(`it.versions.latestVersion ?? ""`)},
		{Label: "Last Deployed At", Value: d.GetString(`it.versions.lastDeployedAt ?? ""`)},
		{Label: "Subdomain Slug", Value: d.GetString(`it.subdomain.slug ?? ""`)},
		{Label: "Subdomain Max Length", Value: d.GetString(`string(it.subdomain.maxLength ?? "")`)},
		{Label: "Latest Run ID", Value: d.GetString(`it.latestProgress.id ?? ""`)},
		{Label: "Latest Run Status", Value: d.GetString(`it.latestProgress.status ?? ""`)},
		{Label: "Created By", Value: d.GetString(`it.createdBy ?? ""`)},
		{Label: "Created", Value: d.GetString("it.createdAt")},
		{Label: "Updated By", Value: d.GetString(`it.updatedBy ?? ""`)},
		{Label: "Updated", Value: d.GetString("it.updatedAt")},
	})
	return nil
}
