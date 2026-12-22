# Coordinate photo-copy writes with permanent gallery deletion

## Goal and scope

Implement per-file coordination in photo-copy's v2 catalog writer. The gallery can permanently delete the original and both thumbnail sizes, including every stored S3 version. A simultaneous upload or repair could leave orphaned bytes or a catalog entry with no file. The two applications must claim the same DynamoDB item before either mutates that asset.

The user approved the lock. Gallery access uses the normal connector key. Do not add a permission list, a readiness flag, a block on re-import or a dependency on a particular gallery deployment. The gallery changes removing the earlier authorization and readiness checks are specified separately. Photo-copy does not issue purge requests or need S3 deletion rights. Leave v1, unrelated import destinations, local files, approval and local Trash alone.

## Shared contract

Use the existing table and library partition. All keys below use the lowercase whole-file SHA-256 ID, never a payload hash, path or local workspace ID.

| Record | Meaning |
| --- | --- |
| `PK = LIBRARY#<library>`, `SK = CONTROL` | Ready v2 catalog with pinned catalogId and generation. Preserve sequence and all unrelated fields. |
| `SK = WRITE#<id>` | Exclusive operation lock. Attribute `owner` is a DynamoDB string. Use a distinct producer operation token such as `PRODUCER#<uuid>`. |
| `SK = MEDIA#<id>` | Current asset, absent after a gallery claim. |
| `SK = REMOVED#<id>` | Most recent gallery removal with numeric sequence and string revision of the deleted row. Retain across re-import. |
| `SK = CHANGE#<20-digit sequence>` | Immutable history. A removal includes id, the deleted revision and Boolean deleted set to true. |

The gallery atomically claims an absent WRITE item, removes matching trashed MEDIA and facets, advances CONTROL and records removal, change and pending cleanup. A gallery owner starts with `PURGE#`. Its attempt and leaseUntil attributes coordinate gallery retries only. An expired attempt does not end ownership. The gallery releases the lock after verifying the original and both thumbnails have no remaining versions or markers. A busy writer makes the gallery skip that item.

## Implementation order

1. In `internal/catalog/gallery.go`, reuse the existing key, consistent read and identity helpers. Acquire with a conditional insert requiring an absent lock and a transaction condition on ready v2 CONTROL, catalogId and generation. Lock operations alone must never advance the media sequence. Keep ownership scoped to one logical operation. Do not share tokens across concurrent jobs.
2. Acquire before the first remote check or write that could lead to an upload. Re-read authoritative MEDIA and the expected revision under the lock. On contention return a retryable per-item busy outcome before any S3 write. Never proceed on an unreadable or malformed lock. Continue independent files where the job supports it.
3. Pass ownership through nested calls. Avoid acquiring twice when migration generates previews or invokes a metadata save. Cover cancellation, failed verification, interrupted jobs and retry paths. Preserve the normal revision and CONTROL checks because gallery metadata edits and Restore may still win a race.
4. Make ownership a condition of every v2 catalog commit. When the commit ends the operation, include a conditional lock delete matching owner in the same transaction. If more writes follow, retain ownership and condition the commit on it. Never address the same lock twice in one transaction. Finish all uploads, including multipart completion or cancellation, before release.
5. On an ambiguous acquire, read back the exact token before proceeding. After a lost commit response, reconcile immutable history and lock ownership before retrying. In `commitGallery`, a removal with the same ID and revision must never prove a producer save succeeded. Once all remote work has stopped, release a failed or no-op operation only if still its owner. Leave ambiguous work locked for recovery. Never unconditionally delete, steal or expire the lock.
6. On restart, reconcile interrupted producer work with durable job evidence. Before releasing a stranded producer lock, prove the prior writer and in-flight requests have stopped, validate the catalog and inspect the committed result. If that cannot be proven, report the affected item for operator recovery. Gallery-owned locks must be recovered in the gallery.

## Paths to cover

| Source in internal/catalog | Required handling |
| --- | --- |
| `app.go` and `cloud.go` | In migrateOne, acquire before Ensure. Hold through S3 verification, saveGallery and preview work. Cover direct v2 Save as well. |
| `gallery.go` | Preserve conditional galleryWrites, unknown fields, cloudTrashed, date edits, indexes, sequence and conflict behavior. Verify lock ownership on retries. |
| `backfill.go` and `thumbnail.go` | Cover backfillOne, generatePreviews, publishPreview and savePreviewChanges. Recheck MEDIA before publishing. Never recreate an absent row during repair. |
| `downsample.go` | Cover downsampleOne and compressPreview through the final metadata save. |
| `app.go` refresh and conflict handling | Preserve local edits and migration readiness. Refresh already clears Migrated and CloudRevision for absent remote items. Distinguish confirmed deletion from a partial or failed listing. |

A deliberate migration after successful cleanup may create the same ID immediately. Generate a fresh revision and a sequence above the removal. Never replay stale metadata or a queued repair as a fresh import. Preserve the old removal and history so disconnected readers and old purge receipts converge correctly.

Review `infra/catalog-v2-policy.example.json` and actual provisioning paths for the transaction operations used, including dynamodb:ConditionCheckItem for standalone condition checks. Keep access restricted to the bound library. No new service, table, index or browser credential is needed.

## Acceptance tests

- Race two producers and a gallery claim in both orders. Only one party writes the file. A foreign lock, including an expired gallery attempt, survives every producer error path.
- Inject a generation change, Restore, lost acquisition reply, lost commit reply, cancellation during upload and stale release after another owner acquires. Check state and bytes as well as returned errors.
- Exercise each write path independently. Block previews and downsampling during pending cleanup. Confirm read-only browsing and other files and libraries still work.
- Model a removal CHANGE reusing the old revision. Refresh, re-import the identical file and replay old requests. The new cloud revision and local files survive.
- Exercise catalogs without any new CONTROL attribute. Follow the repository verification and host build instructions for the resulting code changes. Record actual checks and unresolved risks.

## Rollout and owner test

Until every writer honors the lock, stop older writers before deletion and leave them stopped through retries and verified completion. The owner will personally delete one file, then two selected files, then empty all remaining Trash in the chosen library. Empty Trash includes hidden results. No disposable library is required. This handover grants no authority to deploy, modify a live catalog or delete any user's files.

For cross-repository review, compare the gallery's permanent-trash-deletion change, especially its access and catalog requirements, with `handlers/gallery/purge.mjs` and `handlers/gallery/read.mjs`. The revised requirements supersede earlier instructions to set coordinatedMediaWrites. Never set that attribute to simulate lock support.
