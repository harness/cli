package types

import (
	"context"
	"strings"
)

// ValidationStatus is the post-migration outcome for one coordinate the migration
// reported as present at the destination.
type ValidationStatus string

const (
	ValidationVerified         ValidationStatus = "Verified"
	ValidationMissing          ValidationStatus = "Missing"
	ValidationChecksumMismatch ValidationStatus = "ChecksumMismatch"
	// ValidationError means the destination could not be checked.
	ValidationError ValidationStatus = "Error"
)

// Checksum algorithms recorded in ValidationResult.Checksum.
const (
	ChecksumSHA256 = "sha256"
	ChecksumSHA1   = "sha1"
	ChecksumDigest = "digest"
)

// ValidationResult is one row of the post-migration validation report.
type ValidationResult struct {
	Name         string           `json:"name"`
	Registry     string           `json:"registry"`
	Uri          string           `json:"uri"`
	ArtifactType ArtifactType     `json:"artifactType"`
	Status       ValidationStatus `json:"status"`
	// Checksum is the algorithm compared against the source; empty when only
	// presence could be checked.
	Checksum string `json:"checksum,omitempty"`
	Error    string `json:"error,omitempty"`
}

func (r ValidationResult) Failed() bool {
	return r.Status != ValidationVerified
}

// ExpectedArtifact is a coordinate the migration uploaded or found already present.
// Types covered by the destination index set DestRegistry, Pkg, Version and File;
// every other type sets Check.
type ExpectedArtifact struct {
	Stat         FileStat
	ArtifactType ArtifactType
	DestRegistry string
	Pkg          string
	Version      string
	File         *File
	// Fallback looks the file up without the index, when the index cannot be built.
	Fallback func(ctx context.Context) (bool, error)
	// Check returns the outcome; Name, Registry, Uri and ArtifactType are filled from Stat.
	Check func(ctx context.Context) ValidationResult
}

// CompareDigest compares a source file's checksums with the destination's, preferring
// SHA-256. ok is false when the two sides share no checksum.
func CompareDigest(src *File, dest FileDigest) (algorithm string, match, ok bool) {
	if src == nil {
		return "", false, false
	}
	if s := strings.ToLower(strings.TrimSpace(src.SHA2)); s != "" && dest.SHA256 != "" {
		return ChecksumSHA256, s == dest.SHA256, true
	}
	if s := strings.ToLower(strings.TrimSpace(src.SHA1)); s != "" && dest.SHA1 != "" {
		return ChecksumSHA1, s == dest.SHA1, true
	}
	return "", false, false
}
