# Golden parquet-bitmap fixture

`unit_coverage_v1.parquet` and `unit_coverage_v1.json` are shared byte-for-byte
with the coverage server and the HCli producer. Do not edit them here.

The repos declare the parquet-bitmap row schema independently
(`UnitCoverageRecord` in this package, in HCli, and in harness-code). Nothing at
compile time keeps them in step, and a mismatched column tag does not fail
loudly: parquet decodes the unknown column into a zero value, so the server
would index every report as empty coverage. Each repo reads this same fixture and
asserts the same manifest, so drift fails a test in whichever repo moved.

The parquet file is checked in rather than regenerated at test time on purpose:
reading bytes written by an older `parquet-go` is the compatibility property
worth pinning.

Only the HCli producer regenerates the fixture; copy both files here and into
harness-code in the same change.

# Regression set

`regression/<format>/` holds one sample report per case and its
`<sample>.golden.json`. `TestCoverageRegression` builds a small two-commit git
repository, runs `Write` on each sample in four modes (full and patch, each with
and without representative excludes), and compares the decoded output with the
golden file. These record today's upload, so a refactor that changes one shows
up as a diff. When a change is intended, regenerate and review the diff:

    go test ./modules/ci/coverage/format -run TestCoverageRegression -update
