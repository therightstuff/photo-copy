# Local media library

The `serve` command provides a localhost web interface for Google Takeout imports,
manual categories and tags, selected migration batches, and a local mirror of an
S3/DynamoDB catalog. Run the executable directly on your host. Build it inside
the devcontainer; the UI is embedded, so the host needs no Go, Node, Docker, or
rclone installation for this feature.

## Build in the devcontainer

Run the guided build:

```bash
scripts/build-host.sh
```

Use the arrow keys to select your **host** OS and processor architecture; these
are where the executable will run, rather than the container's platform. The
script remembers the target for subsequent builds. Use
`scripts/build-host.sh --configure` to change it. Build choices live in the
container's `~/.config/photo-copy/build.json` (or `PHOTO_COPY_CONFIG_DIR/build.json`).

For unattended builds, supply the target explicitly, for example
`scripts/build-host.sh darwin arm64` for an Apple Silicon Mac. Other supported
values are shown by `scripts/build-host.sh --help`.

The executable is written into the shared checkout's `dist/` directory, which is
ignored by Git. These builds disable CGO. All commands below are run in a **host
terminal**, outside the devcontainer. Use the matching filename for your host.

## Start locally

Download all ZIP parts from the same Google Takeout export into a host directory.
Keep the original ZIPs intact and outside this checkout. No Google credentials
are needed.

```bash
./dist/photo-copy-darwin-arm64
```

A bare interactive launch immediately offers **Web setup** or **Terminal prompts**.
Web is the first-run default; later launches offer your last completed choice as
the default. Enter accepts it. Both routes explain exactly what the workspace is.

Workspace and Takeout source fields accept pasted paths. **Browse folders…**
opens the operating system's native folder chooser on the computer running the
app, without requiring a typed path. Cancel leaves the field unchanged. Linux
desktops require `zenity`; a host without a desktop cannot display the chooser.

A **workspace** is this host's working folder for extracted media, tags, and
migration progress. Choose an **empty folder**, a path that does not exist yet,
or a previous photo-copy workspace. Put nothing in a new workspace yourself:
the app creates `catalog.db` (catalog, labels, sources, checkpoints) and `media/`
(extracted media, separated by source). Original Takeout ZIPs belong in a separate
source folder **outside** the workspace. Allow space for the extracted library.
An existing workspace must contain `catalog.db` and `media/`; changing workspace
opens another library without moving or deleting your files.

- **Web setup:** the local app address opens a workspace form before any workspace
  is created or opened. Choose **Create / open workspace** to enter the library,
  then configure Takeout sources and S3/DynamoDB using the UI. If a cloud destination
  is remembered, the form shows it and offers to reuse it. For a new workspace,
  uncheck that choice to configure another destination afterward. Existing workspaces restore their own bucket, table, region, library and
  prefix from `catalog.db`, even after you switch workspaces. The checkbox
  applies only to new workspaces. Explicit conflicting flags are rejected.
- **Terminal prompts:** choose the workspace, then enter an existing private S3
  bucket, type `new` to create one with the host's `default` AWS profile, or leave
  it blank for local organization. Missing region/table settings are explained
  and requested. Bucket creation has its own review and confirmation.

Choose either route directly:

```bash
./dist/photo-copy-darwin-arm64 serve --web
./dist/photo-copy-darwin-arm64 serve --configure
```

`--web` needs no interactive terminal and never prompts for a workspace in the
terminal. It cannot be combined with `--configure`, `--create-bucket`, or `--yes`;
use the web Storage setup to create a bucket. Supplying workspace/cloud configuration
flags without `--web` selects the CLI route directly. A fully specified CLI invocation
works unattended; incomplete settings without a terminal produce actionable guidance.
`--port 0` alone still permits the opening choice and chooses a free local port.

Choices are saved on the host in `~/.config/photo-copy/library.json` (or
`PHOTO_COPY_CONFIG_DIR/library.json`) after the selected workspace opens successfully.
Flags override remembered settings. Closing web setup before opening a workspace,
or canceling prompts, leaves the saved configuration unchanged. In prompts, Enter
keeps a displayed default and `-` at the bucket prompt selects local-only mode.
The saved file contains preferences, not AWS credentials. Nothing is imported,
uploaded, or created in AWS until its corresponding action is confirmed.

Open the local app address printed in the terminal. No session link or login is
needed; refreshing the same address works after restarting on the same port.
The server binds only to `127.0.0.1`, checks the exact Host and mutation Origin,
and rejects cross-site browser requests. This is a single-user local application,
not a multiuser or LAN server. Local processes can access the app.

1. In **Bring in your media**, enter an **account / export label** and the
   **host path** to a directory containing every ZIP part of one export, then
   choose **Save & select source**. Source configuration is live and remembered
   per workspace. Saving validates the directory without importing or uploading.
   Choose **Import** to extract the ZIPs and recover capture dates in one job.
   Keep all ZIP parts together so dates can be read from sidecars in other
   parts. The job also checks dates in duplicate year-folder copies and
   can match a JPEG whose XMP was rewritten during import. For JPEGs with
   no reliable date, it also compares decoded pixels against dated copies,
   including photos exported as `[UNSET].jpg`. A shared filename or similar
   appearance alone cannot establish a match.

   New Takeout titles include the album path, for example
   `Winter (2011)/[UNSET].jpg`. The filename stays `[UNSET].jpg`.
   Import automatically checks capture dates and applies corrections to the
   catalog and extracted file times. Review **Import warnings** for dates
   the import could not verify.
   If the workspace has media or catalog data, choose an import mode.

   - **Clean import** clears all local media across every source, including
     edits, labels, import logs and migration checkpoints. It keeps saved
     settings, activity history, original ZIPs and cloud data.
   - **Combine imports** keeps existing media. For matching album paths or
     identical extracted bytes, **Replace** removes the indicated local copy
     and **Rename** keeps both using a numbered filename. Identical content
     still shares one catalog record. Manual date edits are preserved.
   - **Cancel** leaves the workspace library unchanged, even after earlier
     duplicate choices. Reopen the app page to resume a pending prompt.

   The gallery refreshes with activity progress. A clean import clears the
   current filters, selection and gallery, then shows completed files as they
   arrive. If the import fails, the previous library reappears.

   Allow room for a fresh extraction alongside existing files. The app stages
   extraction and date recovery before replacing any files.
2. Use **Saved Takeout source** to switch between exports without restarting.
   Switching also selects that source in the library filter. Choose **All sources**
   to see the combined library. Search by title, description, filename, album path, category, or tag.
   Filter by exact tag/category, date, and migration state. Source-filtered totals
   show that source's unique media. The number in parentheses always counts
   unique photos and videos across all sources, including Trash. **Clear filters**
   returns to all sources and hides Trash. The import summary counts extracted
   files separately from unique items. Files with identical bytes share a
   catalog entry even if they have different names or album paths.

   **Import** automatically prefers dates from Google Photos. Use an export
   made after your edits. Choose **Status → Google Photos dates** to see
   dates identified during import or a previous Google date update. Set
   **From** and **Through** to the same day to narrow the results.

   Select 2 to 640 cards, even across pages, and choose **Mark as duplicates**
   to link them in this workspace. All files and their metadata remain intact.
   Select the group again and choose **Remove duplicate links** to remove
   manual links within the selection. For two items, choose **Remove duplicate link**.
   Links to unselected items and automatic content matches still apply.
   Choose **Status → Duplicates only** to see linked groups alongside photos
   and videos with matching encoded media. Links can join existing groups.
   Import calculates duplicate hashes and saves them in the workspace's
   `catalog.db`. The first scan of an older library fills in missing hashes.
   Completed hashes survive restarts and are reused for identical file bytes
   across imports, even if the name or source changes. Unreadable files can
   be retried later. Trash and filter changes update groups immediately.
   The progress bar shows how many items have been checked, duplicate groups
   found, skipped items, the current filename and elapsed time. Large videos
   can keep the count steady until the file finishes. **Stop scan** returns
   to **All except trash** and keeps completed hashes for your next scan.
   Groups appear together, with your selected sort inside each group.
   Only groups with at least two cards outside Trash matching your current
   filters appear. Trashing the second-to-last copy hides the remaining card.
   Review previews before trashing. Metadata such as orientation or playback
   settings may differ. Re-encoded variants can be missed, and unreadable
   files and cloud-only items without a cached hash need manual links.

   Choose **20**, **50** or **100** items **Per page** in either pagination
   bar. These sizes stay fixed when you use **−** and **+** to resize thumbnails.
   **Auto** shows up to 40, 160, or 640 items at full, half, or quarter
   thumbnail width, rounded down to whole rows. The last page overlaps the previous
   one when needed to stay full. Use **First**, **Last**, **Previous**, **Next**,
   press ← or → in the gallery, drag the slider, or type a starting position
   and press Enter. **Select page** releases focus after each toggle so you
   can use the arrow keys immediately. Typed positions
   run from 1 through the result count minus the page size. Use **Last** to
   reach the final item. This tab remembers filters, sorting, page size, thumbnail size
   and position separately for each workspace. Date pickers use the years
   covered by entries matching the other filters.
   Video cards and the editor show a frame near the start when your browser can decode
   the file. Loading these previews can incur cloud reads for remote media.
   An orange **UNSET** badge beside the review status flags the UNSET marker
   in a title, filename or local path. The **Album** list follows the selected
   source and status. When the last matching card leaves the selected album,
   the gallery returns to **All albums** with the same status filter.
   Choose **Album** to filter by folder and automatically sort by **Album + number**.
   For example, selecting `vacation` includes `vacation(1)`. The last parenthesized
   number before the extension puts `[UNSET](4).jpg` beside `vacation(4).jpg`
   and ahead of `vacation(17).jpg`. Unnumbered files sort first in ascending order.
   Use **All except trash** to compare files even when their content hashes differ.
   You can also choose **Album + number** across all albums. This leaves
   filenames, titles and folder names unchanged.
   **Sort by** sets the primary order and defaults to newest timestamp first.
   Each **Then by** field breaks ties in the preceding fields.
   New media starts **Unreviewed**. Check **Ready for migration** or save an
   edit (including a batch edit) to mark it ready. Uncheck it to undo approval. Later edits leave it unreviewed until you explicitly mark it ready again.
   Use **Select page** or pick up to 640 items individually across pages.
   When matches span multiple pages, **Select all … matching items** captures
   the entire filtered result in its current order, even for 40,000 items.
   Uncheck items or pages to exclude them, or choose **Clear selection**.
   New matches do not join an existing selection. The running app keeps the
   eight latest filter selections across tabs. If one expires or the app
   restarts, select the matches again. Accepted migrations have a separate
   durable queue.

   Use **Edit details**, **Mark ready for migration**, or **Trash selection**.
   In the Trash filter, use **Restore selection**. Above 1,280 selected items,
   the app asks for confirmation because these changes cannot be undone and
   clear undo and redo history. Canceling leaves the selection intact.
   Duplicate linking remains limited to 640 items.
   The gallery remembers your selection across reloads in the same browser tab
   and workspace. Changing filters, sort order or Takeout source clears it.
   Selection actions deselect the affected items when the changes are saved
   or the migration starts. Canceling or a rejected request keeps the selection.
   When a selection action removes items from the current results, the gallery
   returns to the page where you started selecting. During migration, each
   update that removes more items returns to that starting position or the
   last available page if the results have shrunk past it. Updates with no
   removals leave your current page alone.
   **Select item** in the editor updates the selection immediately, even if
   you discard your edits. In fullscreen, the checkbox at the bottom follows
   the displayed photo or video as you navigate with the arrows. Press
   **Space** in fullscreen to select or deselect the displayed item.
   Readiness is optional. You can migrate unreviewed items, including those you explicitly unchecked. Restore items in Trash before migrating them.
   Open **⋮** at the bottom right of a thumbnail or next to fullscreen at the top right of the editor preview.
   Video thumbnails show the duration at the bottom center once the browser reads it. **Rotate left**
   and **Rotate right** turn photos and videos 90° per click. The catalog
   saves the rotation immediately and syncs it as metadata on migration.
   Original files stay unchanged. **Move to Trash** hides
   the item across sources without deleting files or cloud copies. Filter by **Trash** and choose **Restore** to bring it back.
   Readiness and trash are local to the workspace. Editing a trashed item
   leaves it in Trash and respects any explicit removal of approval.
3. Click a title or thumbnail to preview the item and edit its details.
   **Title** includes the album path for new Takeout imports. Clear it and save to use just the
   filename. **Description** is optional and can span multiple lines. These
   edits leave the original file unchanged. Select several items and choose
   **Edit details** to see their shared category and tags. Leave a mixed
   category blank to keep each item’s category or enter one to apply it to all.
   Faded tags belong to only some items and stay on those items when you save.
   Click a faded tag once to add it to all selected items. Click it again to
   remove it from all of them.
   Removing a shared tag from the field removes it from every selected item.
   Choose **Discard** to drop your edits or **Save** to keep them locally.
   If you have unsaved changes, clicking **×**, clicking outside the editor,
   or pressing Escape asks whether to save, discard, or keep editing.
4. **Category** is one broad group, such as Travel. **Tags** are searchable
   details, such as `family, beach, summer`. Both are optional. The note below
   the fields explains how saving affects the selection.
5. In **Category** or **Tags**, type to filter saved values or press ↓ on an
   empty entry to see them all. Click a match or highlight it with ↑ or ↓
   and press Enter or Tab. Escape closes the list. You can also type a new value.
6. Choosing a tag adds a comma and space for the next one. Typing a comma
   opens all saved suggestions. **All tags** stays unfiltered as you type.
   Click a tag there to add it or click a selected tag to remove it.
   Saving trims, lowercases, and deduplicates tags. Categories keep their
   capitalization. Category suggestions stay available even after their last use.
   A tag disappears from suggestions when you remove it from the last item
   in the workspace, across all sources. You can type it again at any time.

Use **Undo** (Cmd+Z or Ctrl+Z) and **Redo** (Cmd+Shift+Z or Ctrl+Shift+Z)
in the footer for saved edits, duplicate links, readiness, Trash, Restore, and metadata conflict
choices. A batch edit counts as one change. Text fields keep their usual
editing shortcuts. A new change clears redo.

History is shared by tabs connected to the running app. It keeps up to 50
changes covering up to 1,280 item snapshots per direction. Restarting the app
or starting an import, migration, or cloud refresh clears history.
Undo never reverses cloud writes or removes saved category suggestions.

Each source gets a stable ID, its own extraction directory under
`media/sources/<id>/`, and its own import log. Keep separate host directories for
separate accounts **and separate export snapshots**; do not replace ZIPs in an
already imported source directory. Choose **Rename** to keep matching filenames from two accounts. Media with identical imported bytes shares one content hash,
title, description, labels, S3 object, and migration status, and appears under both source filters.
Source names, paths, and membership are local workspace settings, not DynamoDB
account metadata; cloud-only media is visible under **All sources**. Renaming a
source by saving the same directory with a new label preserves its ID and resume
log. A moved or new export directory is added as a new source. Existing sources
remain selectable when their disk is disconnected; importing then reports the
missing directory. Changes and switching are blocked while another job runs.

**Upgrading an existing workspace:** previous imports, tags, and checkpoints remain
intact. The last ZIP directory is prefilled for saving as a named source. Old media
without source attribution remains visible under **All sources**. Combining its
original export into a named source adds source attribution by content hash and
retains matching media's labels and migration state; it also needs space for that
source's extracted copy. No manual database migration is required.

The private workspace contains `catalog.db` and `media/`. Back up the workspace
with the app stopped. Do not modify extracted media or the database behind the
app. Only one app process can open a workspace. Retrying a web import stages a new extraction. A canceled batch keeps
completed per-item checkpoints and the unfinished queue. On restart, choose
**Resume migration** to retry. Startup never starts uploads automatically.

Use a different workspace for a different cloud destination. You can start offline
and later launch the same workspace with cloud flags, retaining labels. Keep its
library and prefix unchanged. After its first cloud binding, the workspace refuses
a different bucket, region, table, library or prefix to prevent accidental migration
to an unintended destination.

## Prepare AWS

Choose **Storage setup → Migration format** before connecting a workspace.

| Choice | When to use it | Terminal flag |
| --- | --- | --- |
| **v2 — s3-photo-gallery** (default for new destinations) | New catalog designed for [s3-photo-gallery](https://github.com/industrial-curiosity/s3-photo-gallery) | `--catalog-version 2` |
| **v1 — Photo Copy legacy** | Original catalog format and existing v1 tables | `--catalog-version 1` |

The review dialog and connected destination show the format. It applies to all
batches for that workspace. Older bindings remain v1. Changing the format
requires a separate workspace and table. There is no in-place conversion.

For a v2 trial select **Create a new on-demand table**. Photo Copy creates a
deletion-protected table with a KEYS_ONLY Browse index and initializes CONTROL
for the selected library. Existing v2 tables must already have the active
index and a ready CONTROL record. Keep legacy writers out of the v2 table.
V2 adds verified album memberships, available payload hashes, WebP previews,
independent cloud Trash, category and tag indexes, and a change log. Keep bulk
migration on hold until both writers and access restrictions pass an isolated
rehearsal.

**Gallery previews for new and existing items**

1. Grant Photo Copy GetObject and PutObject for
   `<prefix>/<library>/configuration/thumbnails.json` and both sizes under
   `<prefix>/<library>/thumbnails/v1/<media-id>/` as shown in the
   [v2 policy example](infra/catalog-v2-policy.example.json). Give the gallery
   read access to these private objects. Existing media-only permissions
   may need updating.
2. For videos, open **Browse & organize**. If FFmpeg is missing, choose
   **Install FFmpeg** and confirm the installer. Photo Copy uses Homebrew
   on macOS, WinGet on Windows, or apt-get or dnf with pkexec on Linux.
   Check **Activity** for the result and the launching terminal for installer
   output. If no supported installer is available, install FFmpeg on the
   computer running Photo Copy and restart the app with FFmpeg on PATH.
   Photos need no external tool. Still images are limited to 64 MiB and
   50 million pixels for preview generation.
3. New v2 migrations default to 256 and 1024 pixel WebP files, preserving
   aspect ratio without enlarging small images. The app tries a video frame
   at one second, then the first frame. It verifies each uploaded file by
   SHA-256 before publishing its dimensions and ready status. A failed
   preview leaves the original migrated with a warning in **Activity**.
4. For earlier migrations or retries, choose **Backfill gallery previews**
   and confirm the potential charges. This checks the entire connected v2
   library, including cloud Trash, and skips ready sizes. It uses verified
   local copies first and downloads missing originals from S3 as needed.
   Allow temporary disk space for one video. Originals are never re-uploaded
   by backfill. Expand **Activity log** to follow each file through decoding,
   S3 upload and verification, and the DynamoDB update. Large downloads
   report progress every 64 MiB. Check the final counts and errors before
   refreshing the gallery. Repeating the action retries incomplete sizes. A different object
   at the same key fails verification and is never overwritten.

Use a dedicated private, general-purpose S3 bucket (create one through the app
or supply your own) and a DynamoDB table in the same region. Web Storage setup
can create a new on-demand table or connect an existing one. The table must have
**string `PK` partition key and string
`SK` sort key**, without a TTL on these records. Only v1 works without a GSI. The optional v1
[CloudFormation template](infra/catalog.yaml) creates only a retained, encrypted,
on-demand DynamoDB table; it does not create or modify your bucket. Deploy it
through your normal AWS infrastructure process, then pass its table-name output.
The web app can provision both an S3 bucket and a DynamoDB table after
confirmation. Terminal setup requires an existing table.

Open **Storage setup** and choose **Check AWS credentials** to verify the
AWS account before making changes. This uses the default profile during setup
and the active credentials once connected. The check verifies sign-in only.
Configure the **S3 bucket** first, then the **DynamoDB table**. Connected
workspaces display their saved destination in these sections.

**Choose gallery thumbnail settings**

In a connected v2 library, open **Gallery thumbnails** above **Browse & organize**.
Choose the longest edge and WebP quality for grid thumbnails (96–320 px)
and viewer previews (400–1280 px). Quality 100 uses lossless WebP.
The recommended defaults are 256 px at quality 65 and 1024 px at quality 75.
The existing gallery keys `320.webp` and `1280.webp` stay fixed for compatibility.
DynamoDB records actual dimensions.

The estimate covers the active migration, otherwise the selection or all
matching items across pages. It models two previews per item using 4∶3
images and a rough quality-dependent byte rate. **Test on local photos**
encodes up to five verified local photos sampled from the selection or current
page, without uploading. It uses their measured average instead. Video posters,
small originals and image complexity can change actual storage.

**Save to S3** stores both size and quality choices in the library's
`configuration/thumbnails.json`. If S3 reports a missing file, the recommended
defaults apply. If S3 hides a missing file behind AccessDenied, grant read and
write access to this key and save once to create it. Creation won't replace an
existing configuration. Reload settings before retrying a conflicting change.
Migration, backfill and downsampling read the configuration at job start.
Saving settings never rewrites existing thumbnails.

**Reduce existing thumbnail sizes after migration**

In **Browse & organize**, select migrated items or use **Select all matching items**.
Choose **Downsample thumbnails** and confirm. This clears undo and redo history.
Only smaller replacements are published. The job skips matching settings and
unmigrated items. It can resize an existing lossless preview. To avoid repeated
lossy compression it uses verified local originals for previously compressed
or unreadable previews. Restore missing local copies before retrying. This
action never downloads or changes originals.

Check **Activity** for the reduction in current preview bytes. If interrupted,
repeat the selection and run the action again to reconcile any uploaded previews.
S3 requests, downloads, storage and DynamoDB operations can incur charges.
Versioned buckets retain billable previous versions. To reclaim that space,
review noncurrent version expiration specifically for the library's
`<prefix>/<library>/thumbnails/v1/` prefix. The job never deletes versions or
changes bucket lifecycle settings.

### Configure s3-photo-gallery

In a connected v2 workspace, open **Storage setup**. Under **DynamoDB table**,
**s3-photo-gallery API settings** loads automatically. Photo Copy checks the
catalog identity and generation against DynamoDB each time you open the panel.
Use the refresh icon to check again. The JSON contains the active bucket, table, object
prefix, library, catalog ID and generation. The generation stays a decimal string.

Use the copy icon beside a value to copy just that field, such as the catalog ID.
If your browser blocks clipboard access, use Ctrl+C or ⌘C on the selected value.

Enter the trusted HTTPS origin of your gallery to enable the full JSON export.
The example shown in the empty field is never included automatically. Use the copy icon beside **Full API configuration (JSON)** and merge the
`api` section into your [s3-photo-gallery](https://github.com/industrial-curiosity/s3-photo-gallery)
configuration. The empty `verifiers` object is a placeholder. Preserve existing
verifier digests or install them using the gallery's authentication setup.
Photo Copy does not generate connector keys, change CORS or deploy the gallery.

### Optional DynamoDB backups

For a new or existing table, open **Storage setup → DynamoDB table → Backups** and
set **Point-in-time recovery** to **Enable if off (paid)**. Choose 1–35 days
(default 35), review the proposal and confirm. **Leave unchanged** skips
backup checks and changes. Both v1 and v2 support this option.

For an already connected table, choose **Check status** next to
**Point-in-time recovery**. This uses the connected AWS credentials. If recovery is
disabled, check the displayed table and region, choose a window and click
**Enable recovery (paid)**. Photo Copy checks again before enabling and verifies the
result. It preserves existing recovery windows and never disables backups.
You do not have to reconnect the bucket or migrate the media again.

[Point-in-time recovery](https://docs.aws.amazon.com/amazondynamodb/latest/developerguide/Point-in-time-recovery.html)
protects the DynamoDB catalog from activation onward. S3 originals are separate.
AWS charges apply. Grant `dynamodb:DescribeContinuousBackups` for status and
`dynamodb:UpdateContinuousBackups` for activation on the selected table.
Activation also uses the normal catalog validation permissions. See
`OptionalCatalogBackups` in the [setup policy](infra/bucket-setup-policy.example.json).
If verification fails, recheck the table before retrying. A table created
during an incomplete setup is retained. Retry with **Use an existing table**.

#### Manual and monthly snapshots

After connecting a v1 or v2 table, open **Storage setup → DynamoDB table → Backups**.
You can use snapshots alongside point-in-time recovery. Each snapshot covers the
entire table, including any other libraries in it. Neither option backs up S3
media. Review [DynamoDB pricing](https://aws.amazon.com/dynamodb/pricing/)
for manual backups and point-in-time recovery and
[AWS Backup pricing](https://aws.amazon.com/backup/pricing/) for monthly
backups, cold storage and restores.

- **Manual snapshot** requests an on-demand DynamoDB backup. Supply a name or
  accept the timestamped name at review. Check availability in DynamoDB before
  relying on it. It incurs storage charges until deleted there. If a request
  times out, check for an existing backup before submitting another.
- **Monthly snapshots** creates or updates an AWS Backup plan for the
  connected table. Select a day from 1 to 28 so it occurs every month. The
  scheduled start is 05:00 UTC. Expiration is measured in days from creation,
  defaulting to 365. Optional cold storage requires
  [advanced DynamoDB backup features](https://docs.aws.amazon.com/aws-backup/latest/devguide/advanced-ddb-backup.html)
  and at least 90 days after the transition before expiration. For example,
  moving after 30 days requires a total retention of at least 120 days.

Before scheduling, check for overlapping plans in AWS Backup. Enable DynamoDB
in the connected region's AWS Backup settings and choose an existing vault.
Opening **Monthly snapshots** looks up `AWSBackupDefaultServiceRole` in the
connected account. If AWS reports it missing, choose **Set up default backup
role**. Review the account and permissions, then choose **Create role** or
**Cancel**. Photo Copy uses the new role for the proposal. Scheduling still
requires separate confirmation.

The [AWS default role](https://docs.aws.amazon.com/aws-backup/latest/devguide/iam-service-roles.html)
trusts AWS Backup and uses both `AWSBackupServiceRolePolicyForBackup` and
`AWSBackupServiceRolePolicyForRestores`. These policies grant permissions
across supported resources in the account. For narrower permissions, choose
**Use a different role** and enter an existing role name. Lookup requires
`iam:GetRole`. If lookup is denied, you can enter a full ARN. Photo Copy
never creates a custom role or adds permissions to an existing role.

Role creation requires `iam:CreateRole` and `iam:AttachRolePolicy`. See the
[optional role setup policy](infra/catalog-backup-role-setup-policy.example.json).
Replace `YOUR-ACCOUNT` and grant these permissions only to a trusted setup
identity for the duration of setup. If creation only partially succeeds,
check the role's trust and both policy attachments in IAM before scheduling.
Choose **Check role** to reload its ARN. This lookup checks existence only.
For the default role, use `service-role/AWSBackupDefaultServiceRole` for
`YOUR-BACKUP-ROLE-PATH-AND-NAME` in the snapshot policy.

The app checks regional settings without changing them. The
[optional snapshot policy](infra/catalog-snapshots-policy.example.json)
supplements normal catalog validation access. Replace the placeholders and
restrict role passing to the designated service role. The plan permissions
cover plans in the specified account and region, so use a trusted setup role.

Choose **Review schedule** to compare the current Photo Copy plan with your
proposed settings. Review reads AWS Backup without changing it. Choose
**Create monthly plan** for a new schedule or **Apply changes** to update
the existing plan. Matching schedules need no action. Changing the role
creates a replacement table assignment before removing the old one.
If setup stopped before assigning the table, review again to finish setup.

Existing setup roles may need the updated snapshot policy. Review requires
`backup:ListBackupPlans` and `backup:GetBackupSelection` in addition to the
plan and assignment reads. Updates require `backup:UpdateBackupPlan` and
role replacements also require `backup:DeleteBackupSelection`. AWS runs the
schedule even when photo-copy is closed. Check job success, other schedules
and plans with custom rules or multiple assignments in AWS Backup.

### Connect a workspace

Use `serve --configure` to add the bucket, region, and table to an offline
workspace after creating the resources; its existing labels remain intact.
A workspace already bound to one cloud destination still requires a different
workspace when you change that destination. Reconfiguration opens the chosen
workspace; it does not move or delete existing media.

Configure credentials **on the host** using the standard AWS SDK credential chain,
for example an AWS SSO profile. Do not put keys in the browser or command arguments.
This command uses the AWS SDK, independently of the legacy CLI's `config s3` files:

```bash
AWS_PROFILE=photo-migration ./dist/photo-copy-darwin-arm64 serve \
  --workspace "$HOME/PhotoCopyCloudLibrary" --library personal \
  --region YOUR-REGION --bucket YOUR-BUCKET --table YOUR-TABLE
```

The default dedicated object prefix is `photo-copy`; override it with `--prefix`
on the first launch if needed. Keep the same library, prefix, bucket, region,
and table on subsequent launches and other devices. Objects use keys such as
`photo-copy/personal/media/<sha256>`. Existing objects from the legacy `s3 upload`
command are **not** automatically adopted into this catalog.

### Create a bucket through the app

Both entry points support this:

- **Guided startup:** choose Terminal prompts on a bare launch, or run `serve --configure`, and type `new` at
  the bucket prompt. Enter a name prefix, region and existing catalog table. Review
  the generated bucket name and AWS account, then type `create` to confirm.
- **Web interface:** open **Storage setup**, choose **Create a new bucket**, enter
  the prefix, select a region (shown by ID and name), and choose an existing
  table or **Create a new on-demand table**. Enter the table name and choose
  **Review storage setup**.
  Review the account, name and costs, then choose **Create & configure storage**.
  An offline workspace connects without a restart after setup succeeds.
  **Storage setup** starts expanded on page load. Collapse it manually if desired.

Creation explicitly selects the host's shared AWS profile named `default`, rather than an alternate `AWS_PROFILE` or ambient access-key fallback.
The selected profile's own credential-source and role settings are honored. Static keys,
SSO and role-based default profiles use the SDK's supported profile mechanisms;
log in to the default profile on the host first. Creation never imports or stores
credentials in the app. Account identity is checked and displayed before writes.
The workspace saves the default-profile preference for later transfers.
Older workspaces inherit it on first reopen if the last saved bucket and table
match. Otherwise they use the host's normal AWS credential chain. Plain existing-bucket CLI startup retains its existing credential
chain when no profile preference was saved.

The prefix must be 3–38 lowercase letters/digits/hyphens, starting and ending with
an alphanumeric character. The app appends a random suffix for a unique final
name and remembers that final name. It refuses to adopt an existing bucket during
creation, never retries CreateBucket automatically, and never deletes a bucket.
These guards also avoid the us-east-1 behavior where repeating CreateBucket for
an owned bucket can reset its ACLs.

For unattended creation, supply all values and explicit confirmation:

```bash
./dist/photo-copy-darwin-arm64 serve --workspace "$HOME/PhotoCopyCloudLibrary" \
  --create-bucket --bucket photo-copy-media --region YOUR-REGION \
  --table YOUR-TABLE --yes
```

`--create-bucket` and `--yes` are one-time actions, never remembered instructions
to create another bucket on the next launch. The existing DynamoDB table is checked before creation, avoiding an unusable
workspace binding when its name or schema is wrong. A failed step reports the
bucket's name and whether creation was confirmed. Partially configured buckets remain in
AWS and are not selected for migration. Finish their settings manually, then use
the existing-bucket flow; retrying creation proposes a new random name.
If the app stops before reporting a result, inspect buckets matching your chosen
prefix in the default account's S3 console, then check their properties before
using the existing-bucket flow. Creation is never resumed automatically.

### Create a catalog table in the browser

Web table creation uses on-demand billing with string partition key `PK` and
sort key `SK`. Review shows whether the table will be created or reused, together
with its name, region, account and AWS costs. Creation requires
`dynamodb:CreateTable` and `dynamodb:DescribeTable`; the setup policy example
scopes these to the selected table. The app waits for the new table to become
ACTIVE before proceeding. Existing tables are inspected without modification.
If a later setup step fails, created resources remain in AWS: inspect them and
retry with the existing-table/bucket options. Creation is never resumed
automatically and the app never deletes tables.

### Properties required when creating a bucket yourself

The same checklist appears in the terminal and web interface. Configure:

| Property | Required setting |
| --- | --- |
| Type, ownership and location | Dedicated **general-purpose** bucket, in the chosen region and default profile's account |
| Block Public Access | All four options enabled |
| Object Ownership | **Bucket owner enforced**, ACLs disabled |
| Default encryption | **SSE-S3 / AES-256** |
| Versioning | **Enabled** |
| Transport policy | Deny non-HTTPS requests to the bucket and every object; AWS service principals may be exempted |
| Sharing | No public or cross-account Allow grants; explicit same-account principals are supported |
| Multipart lifecycle | Enabled **all-objects** rule aborting incomplete multipart uploads after **7 days** |
| Completed media and versions | No enabled expiration or storage-class transition rules anywhere in this dedicated bucket |
| Object storage | Keep media readable in **STANDARD** for previews and verification |

The browser talks to the local app, which accesses S3 on the server side. S3
website hosting, public ACLs, and CORS changes are not needed.

Versioning retains older copies and increases storage usage. No application fee
is added for bucket setup; normal AWS storage, requests, versions and data-transfer
charges apply. There is no automatic expiry of completed media or old versions.
See [S3 pricing](https://aws.amazon.com/s3/pricing/).

For an existing bucket in the web UI, choose **Use an existing bucket**, enter its
name/region/table and choose **Review storage setup**, then **Check & use existing
bucket**. This first verifies that the selected DynamoDB table is ACTIVE and has string
keys PK/SK, then reads bucket ownership, region, public-access controls, encryption,
versioning, lifecycle and policy. It does not rewrite anything. The proposal also
shows an HTTPS-only policy example for the selected bucket; merge its Deny
statement into an existing policy after reviewing other grants. A general example:

```json
{
  "Version": "2012-10-17",
  "Statement": [{
    "Sid": "DenyInsecureTransport",
    "Effect": "Deny",
    "Principal": "*",
    "Action": "s3:*",
    "Resource": ["arn:aws:s3:::YOUR-BUCKET", "arn:aws:s3:::YOUR-BUCKET/*"],
    "Condition": {"Bool": {"aws:SecureTransport": "false", "aws:PrincipalIsAWSService": "false"}}
  }]
}
```

**What this policy means for your photos**

- S3 denies every plain HTTP operation by IAM users and roles on this bucket
  and all its objects. Even an administrator’s Allow cannot override this Deny.
  Check scripts and backup tools for HTTP endpoints before applying the rule.
- The wildcards in `Principal` and `Action` extend the denial to all callers and
  S3 actions that match both conditions. They grant nobody access. HTTPS
  requests still need permission to list, read, write or delete photos.
- [Direct AWS service principals](https://docs.aws.amazon.com/IAM/latest/UserGuide/reference_policies_condition-keys.html#condition-keys-principalisawsservice)
  are exempt from this denial. A service using an IAM role gets no such
  exception. The exception itself grants no permissions.
- Anonymous requests omit `aws:PrincipalIsAWSService`, so the two conditions
  cannot both match. Keep S3 Block Public Access enabled.
- HTTPS protects data in transit. Separate settings control public access
  and encryption at rest. This rule alone cannot prevent an authorized
  user from deleting photos over HTTPS.

The web checker accepts an unconditional transport deny (optionally exempting
AWS services), rather than attempting to prove arbitrary policies with additional
conditions. Startup with an existing `--bucket` prints the checklist when the
bucket is supplied or reconfigured; it does not inspect bucket controls. Use the
web flow to validate them. Choose another workspace before changing an already
bound destination; the app rejects that change before creating a new bucket.

### Setup permissions versus transfer permissions

The default profile needs the bucket-level create/configuration and inspection
permissions plus `dynamodb:DescribeTable` (and `dynamodb:CreateTable` when
creating a table) in [the setup policy example](infra/bucket-setup-policy.example.json).
Replace placeholders and scope creation rights to your chosen name prefix. For
existing-bucket validation, only its bucket and catalog inspection statements are needed. These are
in addition to the runtime permissions below. IAM ownership/policy boundaries may
still deny operations; local mock tests cannot establish live IAM access.

Runtime permissions, restricted to your table and dedicated object prefix:

- S3: `s3:PutObject`, `s3:GetObject`, `s3:AbortMultipartUpload`. HeadObject uses
  `s3:GetObject`. No bucket-list permission is needed: if S3 hides a missing key
  behind AccessDenied, the media uploader attempts conditional creation (`If-None-Match: *`)
  and verifies the result. Existing originals cannot be overwritten.
- DynamoDB: `dynamodb:Query`, `dynamodb:GetItem`, `dynamodb:PutItem`. Restrict
  `dynamodb:LeadingKeys` to `LIBRARY#personal` where practical.
The setup preset uses SSE-S3; its checker does not accept a customer-managed
KMS encryption configuration.

V2 additionally requires `dynamodb:DescribeTable` for migration checks,
`dynamodb:ConditionCheckItem` to validate the catalog when claiming or releasing
a file, and `dynamodb:UpdateItem` and `dynamodb:DeleteItem` to advance CONTROL,
remove obsolete facets and release locks. Add the condition-check permission
to existing producer policies under the same library restriction. The producer queries the base table only.
Use the [v2 producer IAM example](infra/catalog-v2-policy.example.json) together
with setup permissions when creating a table. It grants write access within
the library, including deletion of rows, so restrict it to trusted writers.
No original-object delete is granted.

For v1 see [the parameterized IAM example](infra/catalog-policy.example.json). Replace
all placeholders before using it. Resource creation needs separate administrative
permissions. The app never deletes buckets or completed media. The required seven-day
multipart lifecycle removes abandoned upload parts after a crash.

## Migrate and reconcile

1. Configure storage through startup or the web interface, then import and categorize your export.
2. Select one or more items and choose **Migrate selection**. You can optionally filter by **Ready for migration** first.
   For more than 640 items, check the item count, total media size and destination
   before confirming. This size includes files that may already exist in S3.
   All items in the accepted batch turn grey and show an orange **migrating**
   label, including items waiting their turn. Their controls are disabled and
   **Select page** skips them. Each item unlocks when its attempt finishes.
   If the job stops early, the remaining items unlock too. The gallery
   checks migration status every two seconds when progress updates are set to Manual.
   The app cannot undo a migration. Moving items to Trash leaves cloud copies intact. Uploads use **STANDARD**
   storage regardless of the legacy CLI's Deep Archive default.
3. Each item is content-addressed using SHA-256. The app rehashes its local source,
   conditionally creates an S3 object, reads the remote object back, checks hash
   and size, then writes DynamoDB metadata. Only completion of both steps marks
   the item migrated. Exact duplicate bytes share one catalog item and retain
   their discovered local paths. Metadata-enriched variants with different bytes
   are distinct items.
4. If S3 succeeds and DynamoDB fails, the item stays pending with an error. Retry
   reuses and verifies the existing object. If a DynamoDB response is lost, the
   adapter checks for that exact saved revision before reporting failure.
5. Editing a migrated item's details marks its metadata unsynced. Select it and
   migrate again to sync the changes; existing media is verified and reused.
6. **Refresh & verify cloud** reads every catalog page for this library and
   verifies every referenced S3 object's actual bytes. It imports cloud-only
   metadata into the local catalog, detects missing/corrupt objects and missing
   DynamoDB records, and preserves unsynced local metadata. This is explicit, not
   continuous background synchronization; states describe the last checked state.
7. When another device has changed metadata, a conditional DynamoDB write prevents
   silently overwriting it. Refresh, open the affected item, and choose either
   **Keep local metadata** or **Use cloud metadata**. Keeping local changes
   requires another migration to publish them. If a newer edit races that write,
   the version check fails again.

Cloud-only items can be searched and previewed after refresh, without retaining
local media. Photo Copy generates JPEG previews in memory for HEIC files up to
64 MiB with a 50-megapixel frame limit. Other formats depend on browser support.
Previewing leaves the original in S3 and creates no permanent local copy.

Takeout imports recognize HEIC, PNG and WebP images mislabeled as JPEG and
correct the extracted extension without changing the image bytes. On opening
an existing workspace, Photo Copy checks files with JPEG embedding warnings.
When the local hash matches and the format is recognized, it corrects the
catalog name and default title, clears that warning and marks the record for
sync. Existing files stay at their original paths. Custom titles are preserved.

## Data model and query contract

Local bbolt transactions persist media records, local paths, labels, category
history, and per-item migration state. DynamoDB stores the SHA-256, filename, title,
description, byte size, date, category, tags, object key, and opaque revision.
Private host paths and AWS credentials are never sent in these records.

DynamoDB keys are `PK = LIBRARY#<library>` and `SK = MEDIA#<sha256>`.
A library name within a table identifies one bucket/prefix destination; use a
fresh table or a different library name when setting up another bucket. Cloud refresh
uses a strongly consistent, paginated base-table Query for one library; it never
scans unrelated libraries. Browsing/filtering is performed against the local
mirror. It loads no media bytes for list results, but reads local catalog records
for each filter query. This first version targets a personal library; it has no
cloud-side tag index, semantic search, or AI classifier. A direct cloud query by
tag would require additional access paths. Revisit the local query strategy if
measured filter latency becomes a problem, and add cloud indexes if remote
interactive querying becomes a requirement.

S3 and DynamoDB writes are not a transaction. Per-item checkpoints, content keys,
conditional writes and explicit reconciliation handle partial completion. A
crash after an upload but before indexing can leave an unindexed S3 object;
once the operation is settled, a retry can adopt it after verification. Refresh reads
DynamoDB rather than listing S3, so it cannot discover orphaned objects without
local source records. Preserve your workspace and original exports.

### Coordinate v2 writes with gallery deletion

Photo Copy claims `WRITE#<sha256>` in the selected library before checking or
uploading an original, publishing previews or changing a media record. The final
catalog transaction releases the claim. These extra DynamoDB reads and writes
can increase AWS charges. A busy file can be retried separately. Browsing and
work on other files can continue. For interrupted writes see
[gallery recovery](TROUBLESHOOTING.md#recover-an-interrupted-gallery-write).

After permanent deletion finishes, use **Refresh & verify cloud**, then explicitly
select the local file and choose **Migrate selection** to import it again. The
same bytes get a new cloud revision. Prior removal history remains intact.
Resuming an old queue or repairing previews cannot recreate removed media.
Local files, edits, approval and local Trash survive gallery deletion.

Stop older writers before permanent deletion and keep them stopped through
retries and verified cleanup, including during rollback. No extra CONTROL flag
or gallery connector configuration is needed. For the owner’s acceptance
check in the chosen library, first delete one file permanently, then two
selected files, then empty the remaining Trash. Verify cleanup after each step.
**Empty Trash includes hidden results.** Only the owner should perform these
irreversible steps.

### Pause, stop or resume a migration

If AWS credentials expire or the connection fails, **Migration paused** keeps
the current item and the rest of the queue pending. Restore the connection
or refresh credentials on the computer running Photo Copy. For AWS SSO,
run `aws sso login` with the same profile. Choose **Retry and continue** to
retry the interrupted check or file. If access still fails, the warning
returns. Closing the warning keeps the queue paused. Choose **Review migration
warning** in Activity to reopen it. **Stop** asks before discarding the unfinished queue and keeps
completed uploads. Closing the app while waiting leaves the queue resumable.
File-specific errors still appear in Activity and allow later files to run.

In **Activity**, choose **Pause after current item** to keep the unfinished
queue or **Stop after current item** to discard it after confirmation. Both
wait for the current attempt to finish and save its result, including any
error. Leave the app running until Activity reports the outcome. Choose
**Continue migration** to withdraw a request while the file is in progress.
Completed uploads remain in place. A stopped batch requires a fresh selection
to continue.

After pausing, choose **Review paused migration** in Activity or **Resume or
discard unfinished migrations** near the gallery. You can work on other
items or close the app while paused. **Discard remaining queue** removes
only that batch's retry list.

Reload the same workspace or choose **Storage setup → Check AWS credentials**
after renewing expired credentials on the host. When the workspace is idle,
**Resume unfinished migration?** lists the destination and remaining count for
each interrupted batch. Expand the count to review filenames in pages of 100. Choose **Resume
migration** to retry that batch in its original order, or **Not now** to
leave it for later. Reloading while a migration runs shows its live progress.

The workspace records the queue before starting uploads. Each successful
checkpoint removes that item. Failed and unattempted files remain eligible.
If you edit an item's metadata, trash it, or encounter a metadata conflict,
review it separately and select it again when ready. A clean import clears
the queue. Earlier versions did not save the exact selection. For those
batches, review **Needs attention**, **Not migrated** and **Unsynced changes**
and retry only the intended files. For incomplete previews alone, choose
**Backfill gallery previews**.

## Preservation, cost, and limits

The web importer reuses the existing Takeout importer, including JPEG/MP4 metadata
embedding, album/year deduplication by filename and size, and its 10 GB per-file
limit. Imported media is a derivative of Takeout; retain the complete ZIPs,
including sidecars and unsupported formats. Photos prefer Google's
`photoTakenTime` over JPEG EXIF `DateTimeOriginal` and camera filenames
such as `IMG_20120501_121314.jpg`. The importer cannot distinguish manual
Google edits from other capture dates in this field. Camera times without an offset are interpreted as UTC.
MP4/MOV files prefer Google's timestamp, then movie creation time, then the
filename. Google creation time and ZIP modification time are last resorts
and trigger an import warning.

Google may record an upload as the capture time. If the capture and creation
times are within one second, or a JPEG named `[UNSET]` (including numbered
copies) lacks a creation time, the importer prefers EXIF and camera filenames.
For JPEGs it also looks for stronger dates on matching copies. Import checks exact
decoded pixels across the source and compares detailed resized images in
corresponding albums. Resized matching is an estimate. Conflicting dates of
the same strength are skipped. Without a stronger match the Google timestamp
may still reflect an upload. Corrected dates for migrated items are pending
until migrated again. ZIP parts from
unrelated exports must be in separate source directories. The web app isolates
each named source's extraction and resume log within the shared workspace. The
legacy `google download` CLI still requires separate output directories for
unrelated exports because its resume log uses relative paths.
Use the **Import warnings** filter in Browse & organize, then open a marked
photo or video to review its warnings, including the source and filename.
Warnings are stored locally with the item and survive label changes, resumed
imports and restarts. A metadata or checkpoint warning does not mark an
otherwise successful import as failed. Check affected dates and descriptions
before relying on them. Earlier imports without recorded warnings cannot be
reconstructed from the resume log.
Takeout extraction logs start and end lines with extracted, skipped, failed,
expected, and warning counts, including empty and resumed imports. Metadata or
checkpoint warnings prevent a clean-success summary. The catalog logs its own
start and final outcome after registering the extracted files; a successful
extraction summary alone does not mean the catalog import has finished.

There is no application subscription or hosted web service. AWS bills for S3
storage/requests, DynamoDB storage/reads/writes, and applicable data transfer.
Full-content verification reads each object back to the host **on every migration
retry and cloud refresh**, potentially transferring your entire indexed library.
Cloud previews read additional bytes. Do not move this prefix to Glacier/Deep
Archive while using interactive previews and verification; this app does not
initiate archive restores. Costs depend on your region, volume and account; see
[AWS S3 pricing](https://aws.amazon.com/s3/pricing/) and
[DynamoDB pricing](https://aws.amazon.com/dynamodb/pricing/).

No cloud resources, credentials, or real media are needed for automated tests.
Local tests cover failure recovery, hash verification, conflicts, remembered
labels, request authentication, and mocked AWS requests. They do not establish
live IAM, KMS, or AWS account configuration. Verify a small live batch before
using your full library. This workflow never deletes your Google library.

## Toolchain security review (2026-12-15)

The initial implementation was tested using the existing Go 1.25.14 container.
`govulncheck` reported 17 findings with reachable symbols in that toolchain and
`golang.org/x/text v0.35.0`, plus additional imported-package/module advisories.
This is not a clean security scan; reachability is not proof that every reported
issue is exploitable in this application. No reachable finding was reported for
the newly added AWS SDK or bbolt versions.

The toolchain update is pending the user's decision because it raises the build
requirement and changes the devcontainer base image. The recommended remediation
is Go 1.27.5 and patched networking/text/system dependencies, followed by a fresh
scan and complete verification. See the [Go downloads](https://go.dev/dl/),
[Go HTTP advisory](https://pkg.go.dev/vuln/GO-2026-7052), and
[Unicode normalization advisory](https://pkg.go.dev/vuln/GO-2026-5970).

After setup, startup reuses the saved web or terminal interface without asking
again. Use `serve --web` or `serve --configure` to switch interfaces.

### Review activity

**Activity** shows the current phase below the header. Choose **Dismiss for now** to
temporarily hide a running job and **Show activity** to bring it back. The
result returns automatically when work finishes. Once a phase has a known
total, the banner gives a rough time remaining and refines it as items finish.
Batch counts appear on a separate row below the summary, followed by the
current filename and its processing step together on the third row. The
activity log keeps the name with the full entry. For example,

    [catalog] Migration [3/3] ensuring and verifying cloud object "last.png" · warnings=0 errors=1 successes=1 failures=1 skipped=0

Here the third file is still in progress. Migration counts a success after
saving the local checkpoint. Counts restart for each phase. Warnings and
errors count diagnostics, while successes, failures and skips count files.
During discovery the total can be unknown until the scan finishes. Activity
history includes these per-file entries, so large jobs create longer logs
and filenames can appear in shared logs.

If progress pauses for ten seconds, the banner shows how long it has
been since the last update. The final summary separates
extracted, skipped and failed files. The extraction summary counts provisional warnings. The log announces indexing,
date matching, workspace updates and cleanup as each phase starts. Only the
final catalog message reports the import outcome. **Unverified dates** counts
items still flagged for missing or conflicting capture dates after automatic
recovery. Other warnings can remain even when this count is zero.

Expand **Activity log** to review the output. Choose **Warnings and errors**
under **Log level** to focus on problems, or choose an individual level.
The log opens at the latest entry and follows new output across page breaks.
Scroll up or use **First**, **Earlier**, or **Later** to read at your own pace.
Choose **Last** to jump to the bottom and resume following, even if you are
already on the last page. Changing the log level starts at the latest matching
entry. The same controls work in **Activity history**.
Collapse the log to keep just the summary. The latest result
stays visible until you dismiss it or start another job. **Activity history**
in the header reopens completed, failed and cancelled jobs, newest first.
Dismissal hides the banner and preserves the history.

History and logs live in the workspace's `catalog.db` and survive restarts.
They can include local paths, filenames and error details. They stay local
and have no automatic expiry, so allow space for large imports.

To investigate a failed job or pass it to an agent in another environment, use
the [troubleshooting guide](TROUBLESHOOTING.md).

### Restart from the browser

Choose **Restart app** and confirm to stop active work, close the workspace, and
relaunch the same executable on the same local port. The browser reconnects and
reloads automatically. Completed checkpoints and labels are retained. Choose **Resume migration**
for unfinished uploads after restart. Keep the launching terminal open.
If relaunch fails, the browser reports that it could not reconnect; check the
terminal and start the executable again.

### Disconnect and remove a workspace after migration

Finishing a batch only covers the selected items. Check the other batches,
review failures and verify your uploads. Back up any local-only files, labels
and migration history you need. Keep the original Takeout ZIPs separately.

1. Wait for active work to finish. In **Bring in your media**, choose
   **Workspace cleanup** beside **Import** and check the displayed folder.
2. Choose **Disconnect and quit**. Photo Copy closes the catalog, clears the
   remembered workspace and destination, and exits. It leaves local files,
   AWS credentials, S3 objects and DynamoDB records untouched.
3. Once **Workspace disconnected** appears, move the displayed workspace folder
   to the Trash or Recycle Bin to reclaim space. If you keep it, you can reopen
   it with its saved settings and progress.

Launch Photo Copy without flags to open web setup. If you already removed the
workspace before disconnecting, run `photo-copy serve --web` to choose a new
folder and check whether to reuse the previous storage destination.
