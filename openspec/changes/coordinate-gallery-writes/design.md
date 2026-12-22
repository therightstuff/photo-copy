# Coordinating v2 publication with permanent deletion

## Context

The [handover](../../../docs/gallery-writer-lock.md) defines the producer contract. In the current migration path, `migrateOne` calls `Ensure` before `saveGallery` reads MEDIA. Backfill works from listed rows, downsampling reads a row before compressing, and both call `savePreviewChanges`. A revision condition at the end cannot protect earlier S3 writes. The existing `commitGallery` error path accepts any history entry with matching ID and revision, including a deletion.

The gallery claim described in the handover takes WRITE, removes trashed MEDIA and facets, advances CONTROL, records CHANGE and REMOVED and schedules cleanup atomically. The gallery retains ownership until all versions and markers for the original and both previews are gone. Its attempt and lease fields govern only gallery retries.

## Goals / Non-Goals

Coordinate cooperating writers for one whole-file ID at a time. Preserve read availability, local organization, existing conflict checks and immediate deliberate re-import. Keep public Cloud signatures and v1 behavior. Gallery authorization, deletion, deployment, automated lock expiry and atomic rollback of S3 writes are outside this change.

## Decisions

### Bind every operation to the catalog and file

Reuse the normal host AWS profile, table and library selected at setup. Both initial Open and live storage binding already pin catalog identity. Reuse `record`, `readRecord`, `control` and `galleryIdentity`. Bind the operation to that client, destination, catalogId, generation, validated original ID and a random `PRODUCER#` token from the existing revision generator. A standalone client must pin the validated identity for the operation even without a saved workspace. Never store current ownership on a shared client.

Use a transaction with a standalone CONTROL condition (schemaVersion 2, state ready, pinned catalogId and generation) and a conditional absent-only WRITE put. No sequence comparison is necessary for acquisition. A global lock would block unrelated files. A lease could expire while a slow upload is still running. Strongly read the exact lock on contention or uncertain response. Treat valid foreign owners as busy and malformed records or failed reads as errors. Preserve ambiguous acquisition evidence even on a missing read. Never proceed without confirmed ownership.

### Keep the same operation through publication

Use a private operation handle passed down the write path. Preserve the public entry points with wrappers for standalone calls. Local source hashing and library settings reads can precede the claim. Under it, re-read MEDIA and compare the expected revision before object access. Preserve the exact already-saved metadata retry check. Recheck the pinned catalog, ownership and expected MEDIA state before each preview publication or replacement.

- Migration holds the claim across Ensure, verification, payload calculation, saveGallery and nested preview generation. Direct v2 Save claims independently. Standalone v2 Ensure must also guard object writes and cannot bypass removal checks.
- Backfill treats a listing as a candidate. Downsampling validates the local cloud revision. Use the freshly read matching row through generatePreviews, publishPreview or compressPreview and savePreviewChanges. Reject absent or stale repair targets. Retain conditional creation, ETag replacement and byte verification.
- Stop further publication on lost ownership, uncertain writes or cancellation. Propagate these through preview error aggregation and migration warning handling. Preserve ordinary recoverable preview warnings and verified partial progress when ownership is certain. Keep busy distinct from a job-wide cloud outage.

### Publish once and reconcile uncertain results

Extend `galleryWrites` with one owner-conditioned Delete on final publication, or one ConditionCheck if more work follows. Keep the existing sequence, ready state, schema, identity, expected revision or absence and immutable change conditions. Preserve unknown fields and numeric precision, albums, manual dates, cloudTrashed, Browse keys and facet/category updates. The 55-action fixture grows to 56. No lock record carries Browse keys.

Persist the candidate sequence, revision and request identity before submission. Reuse a DynamoDB client request token only for identical transaction input. On an uncertain result, strongly read the pinned CONTROL, exact zero-padded CHANGE, WRITE and current MEDIA. Require matching ID and revision and a valid non-removal change (deleted absent or Boolean false). Reject malformed markers. A final commit must have consumed its token, an intermediate commit must still own it. Never touch a successor. Reconcile newer MEDIA or removal separately before marking current local state. A different occupied sequence permits bounded, cancellable retry with a new request token only while ownership, catalog and expected revision still match. An empty history read alone cannot disprove a delayed commit.

### Record interruption evidence outside the migration queue

Use a separate bucket in the existing bbolt workspace keyed by destination, file and operation token. The pending migration queue can be discarded and does not cover repair. Record intent before acquisition, operation kind, expected and proposed revisions, owner, identity, request identities, candidate change and outstanding write phase. Mark a mutation outstanding durably before dispatch and settled only after a definitive result. Stop on persistence failure. Keep evidence through remote reconciliation and local checkpoint, including pause or stop. Without workspace evidence, report an unresolved direct call by destination and ID for operator recovery.

Join upload workers and observe completion or abort including errors from the pinned transfer manager. A canceled context, timeout, successful local return after an ambiguous attempt or elapsed lease cannot alone prove quiescence. Use a bounded cleanup context for reconciliation after cancellation. When work definitively stopped without publication, transact an owner-conditioned delete with pinned CONTROL validation. Preserve failures from cleanup. Never release on an unresolved mutating request.

On workspace reopen or live rebind, reconcile recorded operations for that destination without blocking offline browsing. Exclusive workspace ownership plus durable evidence that no mutation remains in flight can establish a stopped local writer. Validate identity and inspect lock, history, MEDIA and removal before conditional cleanup. A confirmed final commit needs local reconciliation only. An unmatched token, copied or incomplete evidence, outstanding request or changed catalog cannot authorize release. Identify affected library, item and phase in Activity. Operators must establish writer shutdown, request settlement and catalog outcome before conditional recovery. Route PURGE claims to gallery recovery. Never infer safety from age.

### Separate fresh selection from replay

Keep the existing complete paginated listing before Refresh mutates local state. Revalidate the pinned catalog and strongly confirm missing v2 rows before clearing Migrated and CloudRevision and setting Dirty. Preserve edits, readiness and local state. Resolve must continue to report disappearance without saving stale metadata.

Carry fresh selection versus resume from the migration entry point through queue processing. Under the claim, read `REMOVED#<id>` for absent MEDIA. Validate its numeric sequence against CONTROL and its string revision. An expected existing revision that vanished conflicts. Only a deliberate fresh migration with a verified source and no stale expectation may recreate removed media. Generate and checkpoint a new revision before publication, use the absent-row condition, and advance beyond the removal. Preserve all history and REMOVED. A retry may reconcile an already committed result but cannot turn an old selection into authorization to recreate a removed file. No cooldown or gallery readiness check applies.

### Keep permissions library-scoped

Add `dynamodb:ConditionCheckItem` alongside the existing item actions under the same table ARN and LeadingKeys conditions in the [v2 policy](../../../infra/catalog-v2-policy.example.json). [AWS transaction authorization](https://docs.aws.amazon.com/amazondynamodb/latest/developerguide/transaction-apis-iam.html) maps other actions to their underlying item permissions. The v2 CreateCatalog path creates Browse and initializes CONTROL without issuing IAM grants. The legacy CloudFormation template has no Browse index. Neither needs schema changes. Keep S3 permissions and the normal gallery connector key unchanged.

## Risks / Trade-offs

- Acquisition adds one two-action transaction per attempt. Publication adds one lock action. Strong reads, conditional cleanup, retries and local journal writes add cost and latency. Charges depend on region, item size and traffic. No new service or idle worker is needed.
- S3 and DynamoDB cannot commit together. A failed save can leave verified bytes for later reconciliation. An uncertain write can block that file until operator recovery. This protects against late writes without denying access to other files.
- The accessible [gallery reader](https://github.com/industrial-curiosity/s3-photo-gallery/blob/2dd3606fa0d479b29fb9441c0aaac6360a632395/handlers/gallery/read.mjs) expects MEDIA for changes. That revision lacks the requested deletion change and purge handler. The handover defines the proposed contract. Cross-repository verification of the revised reader, purge and access rules is outstanding.

## Migration Plan

1. Update scoped producer permissions where missing and install the rebuilt host binary. Existing ready catalogs require no backfill or extra CONTROL fields. Never set `coordinatedMediaWrites`.
2. Until every writer participates, stop older writers before permanent deletion through retries and verified cleanup. Apply the same precaution during rollback. Preserve journal evidence and outstanding claims.
3. The owner alone performs the chosen-library acceptance sequence of one file, two selected files and then all remaining Trash including hidden results. No disposable library is required. This plan authorizes no live changes.
