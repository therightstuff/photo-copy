# Implement gallery writer coordination

## 1. Claims and evidence

- [ ] 1.1 Extend the gallery and thumbnail HTTP fixtures to model atomic conditional transactions, versioned object bytes, gallery claims, dropped replies and deterministic request barriers. Keep the maximum-tag facet assertions.
- [ ] 1.2 Add per-operation bbolt evidence and durable phase transitions independent of pending migrations. Cover workspace reopen, failed persistence and queue discard.
- [ ] 1.3 Implement pinned acquisition, consistent readback, per-item busy reporting and conditional cleanup in the v2 writer. Test both producer and purge winners, two producers, malformed locks, expired gallery attempts, lost replies, replacement catalogs and stale releases.
- [ ] 1.4 Add ConditionCheckItem to the library-scoped v2 producer example. Check action coverage and LeadingKeys against actual requests and unchanged setup paths.

## 2. Publication and recovery

- [ ] 2.1 Extend galleryWrites and commitGallery with exactly one lock action, durable transaction identity and history reconciliation. Test final delete, retained ownership, competing sequences, wrong owner, Restore, lost replies and a deletion with the same revision through Save or migration.
- [ ] 2.2 Guard direct v2 Save and Ensure and carry the migration claim through original verification, nested saveGallery and both previews. Preserve exact retry, metadata, date, Trash, Browse and facet behavior.
- [ ] 2.3 Track outstanding S3 attempts through multipart completion or abort. Propagate ambiguous writes past warning handlers. Exercise cancellation, failed abort, failed verification and no-op cleanup with synchronized fakes.
- [ ] 2.4 Guard backfillOne and downsampleOne through generatePreviews, publishPreview, compressPreview and savePreviewChanges. Test each public job against pending cleanup, changed and absent rows, conditional object failures and partial success.
- [ ] 2.5 Reconcile interrupted operations on open and live binding. Test settled failures, committed but uncheckpointed saves, lost evidence, outstanding requests, changed identity and foreign owners. Assert operator diagnostics and continued browsing.

## 3. Refresh and re-import

- [ ] 3.1 Extend Refresh absence checks and exercise Resolve against disappearance, partial pagination, failed reads and concurrent edits. Assert local paths, bytes, edits, approval, readiness and Trash survive.
- [ ] 3.2 Carry deliberate selection versus resume through migration. Validate REMOVED under ownership and checkpoint a fresh revision for deliberate re-import. Exercise cleanup, refresh, identical-file re-import and replay of stale saves, queues, repairs and removal receipts.
- [ ] 3.3 Assert exact sequence, retained history, lock owner, original and preview bytes across races. Cover untouched libraries, other batch items, v1, unrelated destinations and ready v2 CONTROL without extra attributes.

## 4. Operator guidance and verification

- [ ] 4.1 Update LOCAL_LIBRARY.md for scoped permissions, contention, re-import and mixed-version rollout. Add interrupted writer diagnosis and safe recovery to TROUBLESHOOTING.md, including gallery ownership and rollback precautions.
- [ ] 4.2 Run the focused catalog regressions and scripts/verify.sh including golangci-lint run ./... and go test ./... in the devcontainer. Record outcomes and unresolved risks.
- [ ] 4.3 From the final implementation checkout run scripts/build-host.sh for the requested or saved target and all existing dist targets. Use a temporary PHOTO_COPY_CONFIG_DIR for additional explicit targets. Verify and report each executable path and any changed embedded assets.
- [ ] 4.4 Document the owner-only acceptance sequence from the design, including hidden Trash results. Keep live deletion and deployment outside automated verification.
