# Coordinate v2 catalog writes with gallery deletion

## Why

Permanent gallery deletion can remove every version of an original and both previews while photo-copy uploads or repairs them. A metadata revision check happens too late to prevent orphaned objects or a catalog entry pointing to missing bytes.

## What Changes

- Claim the gallery's per-file DynamoDB lock before checking or writing objects for migration, direct saves, backfill and downsampling.
- Keep the claim through verification and publication. Make ownership part of each catalog transaction and release it atomically on the last commit.
- Report contention per item, reconcile uncertain replies and recover interrupted work only from sufficient evidence.
- Preserve local edits and deletion history. Allow deliberate re-import immediately after cleanup with a fresh revision while rejecting stale work.
- Document library-scoped transaction permissions, recovery and safe operation alongside older writers.

## Capabilities

### New Capabilities

- `gallery-writer-lock` coordinates producer writes, recovery and re-import with permanent gallery deletion in a shared v2 library.

### Modified Capabilities

None. The repository has no baseline OpenSpec capabilities.

## Impact

The [producer handover](../../../docs/gallery-writer-lock.md) governs this change. It affects the Go catalog writer, local bbolt checkpoints, the v2 producer policy example, tests and operator guidance. Existing DynamoDB and S3 resources serve both applications. Extra consistent reads and transactional writes incur usage charges. An interrupted operation can leave one file unavailable for writes until recovery.

Gallery authorization and purge implementation remain separate. No new service, index, browser credentials, S3 deletion permission, readiness flag or deployment dependency is introduced. Legacy catalogs, other destinations, local files, approval and local Trash retain their behavior.
