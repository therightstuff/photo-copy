# Gallery writer lock

## ADDED Requirements

### Requirement: Exclusive per-file claim

Before any v2 remote object check that can lead to publication, the producer SHALL transact an absent-only put of `WRITE#<id>` in `LIBRARY#<library>` with a unique string owner `PRODUCER#<token>` and a condition on ready schema 2 CONTROL with the pinned catalogId and generation. The ID MUST be the lowercase SHA-256 of the entire original. Lock operations alone SHALL preserve CONTROL and history.

#### Scenario: Competing operations

- **WHEN** two producers and a gallery claim contend for one file in either order
- **THEN** only the winner may mutate its objects, a losing producer reports a retryable busy item before any upload, and a losing gallery claim can skip the file
- **AND** browsing, independent batch items and the same ID in other libraries remain available

#### Scenario: Expired gallery attempt or invalid lock

- **WHEN** a PURGE# owner has an expired leaseUntil, another producer holds the lock, or ownership is malformed or unreadable
- **THEN** photo-copy neither mutates the asset nor takes over, expires or removes the lock
- **AND** it distinguishes contention from invalid data or a failed read

#### Scenario: Existing catalog and replacement catalog

- **WHEN** a ready pinned v2 catalog has no additional readiness attribute
- **THEN** acquisition works with the normal control fields and leaves the sequence unchanged
- **AND** a changed generation, changed catalogId, wrong schema or non-ready state prevents acquisition

#### Scenario: Acquisition reply lost

- **WHEN** the acquire response is uncertain
- **THEN** the producer proceeds only after strongly reading its exact owner and validating the bound catalog
- **AND** absence alone does not establish that a delayed request failed

### Requirement: One owner across every publication path

Each v2 operation SHALL strongly re-read MEDIA and validate the expected state under ownership before publishing. It SHALL retain the same token through all nested work, verification and final save. A repair MUST target an existing matching revision.

#### Scenario: Migration includes preview work

- **WHEN** migration checks, uploads or reuses an original and generates previews
- **THEN** ownership precedes Ensure and covers byte verification, both preview sizes and metadata publication without reacquisition

#### Scenario: Independent metadata save

- **WHEN** direct v2 Save encounters a lock or stale expected revision
- **THEN** it cannot overwrite or recreate the row and leaves the other owner's work intact

#### Scenario: Preview maintenance races cleanup

- **WHEN** backfill or downsampling reaches a previously listed item under purge, missing or replaced before publication
- **THEN** it skips mutation of both preview sizes and never creates MEDIA
- **AND** an eligible repair retains ownership through conditional object writes, verification and preview status commit

### Requirement: Atomic publication and trustworthy retries

Each v2 catalog commit SHALL address the lock once, conditioning its deletion on exact ownership for a final commit or checking that owner for an intermediate commit. It MUST retain conditional MEDIA, CONTROL and immutable CHANGE writes, facet maintenance and existing metadata preservation.

#### Scenario: Concurrent gallery edit or Restore

- **WHEN** a revision, pinned identity or owner changes before commit
- **THEN** the stale transaction publishes no changes and cannot release another owner's lock
- **AND** a valid retry preserves unknown fields, cloud Trash, manual dates, memberships, facets and Browse keys

#### Scenario: Another item advances the sequence

- **WHEN** an unrelated commit takes the candidate sequence
- **THEN** a retry can allocate the next sequence only after reconciling history, current revision, CONTROL and exact ownership

#### Scenario: Lost final response followed by another claim

- **WHEN** the exact immutable producer change proves the final transaction committed and its token is gone
- **THEN** the producer records that outcome without repeating writes or deleting a successor's claim

#### Scenario: Removal reuses the deleted revision

- **WHEN** a candidate CHANGE matches ID and revision but carries Boolean deleted set to true
- **THEN** it cannot establish producer success or justify replaying a stale save

### Requirement: Safe completion and recovery

The producer SHALL finish or cancel all remote writes including multipart work before releasing ownership. Failed and no-op operations SHALL release only their own lock after proving work stopped. On restart the application MUST reconcile durable operation evidence with the pinned catalog, lock and committed result before recovery.

#### Scenario: Cancellation or failed verification

- **WHEN** cancellation, a failed verification or a no-op ends an operation
- **THEN** confirmed quiescence permits conditional release without advancing the sequence
- **AND** uncertain completion or abort keeps the claim unresolved and reports the affected item

#### Scenario: Interrupted operation

- **WHEN** the application reopens a workspace with interrupted producer work
- **THEN** only proof that the previous writer and requests stopped, a matching catalog and owner, and a reconciled outcome permit stranded lock release
- **AND** missing proof requires operator recovery, while gallery-owned claims remain exclusively for gallery recovery

### Requirement: Deletion-aware reconciliation and deliberate re-import

Photo-copy SHALL preserve local files, edits, approval, readiness and local Trash during cloud reconciliation. It MUST distinguish confirmed absence from partial listing and deliberate migration from retries or repair.

#### Scenario: Failed or partial refresh

- **WHEN** a listing fails, ends prematurely or cannot validate the destination
- **THEN** omission alone clears no migration state or cloud revision and authorizes no recreation

#### Scenario: Identical file selected after cleanup

- **WHEN** refresh confirms absence and the user selects the same file for migration after cleanup
- **THEN** refresh clears Migrated and CloudRevision and marks the item dirty, and migration can publish immediately with a fresh revision and sequence above the numeric removal sequence
- **AND** the latest REMOVED record, prior history and local bytes survive

#### Scenario: Old work replayed

- **WHEN** an interrupted batch, stale save, queued repair or old removal receipt refers to a deleted revision
- **THEN** photo-copy cannot use it to recreate absent media or replace a later import

### Requirement: Bounded producer access

Photo-copy SHALL use the bound library and existing host credentials, including authorization for transaction condition checks. It SHALL require no purge calls, S3 deletion rights, connector allowlist, browser credentials, gallery deployment check or new CONTROL flag.

#### Scenario: Existing setup

- **WHEN** an operator uses a v2 destination with the scoped producer permissions
- **THEN** normal migration needs no gallery configuration and lock access remains in the selected partition
- **AND** legacy catalog and unrelated destination behavior is unchanged
