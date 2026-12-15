# Google Photos to S3

For a host-run web interface with remembered tags, batch selection, and an
S3/DynamoDB catalog, see [the local library guide](LOCAL_LIBRARY.md). The steps
below describe the original CLI-only workflow, which does not populate DynamoDB.

Use the development container for these steps. Start with a small export and
inspect the files and reports before processing your whole library. None of these
steps deletes Google Photos, local files, or destination objects.

## Prepare an export and workspace

1. Request a Google Photos ZIP export from [Google Takeout](https://takeout.google.com/).
   Select Google Photos and all the albums/year folders you need. Download every
   ZIP part from the same export. Keep the JSON sidecars inside the archives.
   Google's [export instructions](https://support.google.com/accounts/answer/3024190)
   explain selection and delivery. Exporting does not delete your Google data.
2. Keep the ZIPs outside the repository. The devcontainer does not mount your
   host photo library. Deliberately add only the export directory as a read-only
   bind mount in your local devcontainer configuration if you need host files:

   ```json
   "source=/absolute/path/to/takeout-zips,target=/data/takeout,type=bind,readonly"
   ```

   Add this entry to the existing `mounts` array and rebuild the container. Do
   not commit your local mount path. Alternatively, copy your export into the
   running container at `/home/developer/takeout-zips` using `docker cp`.
3. Allocate room for the ZIPs, extracted media, and temporary metadata rewrites.
   Inside the container, use `/home/developer/migration` for private working data.
   Container-local data is lost when the container is removed; keep the original
   export on your host or another durable disk. A dedicated data volume is an
   alternative when working with large exports.

The import selects supported media extensions and skips JSON and other nonmedia
files. It also deduplicates album/year copies using filename and uncompressed
size, not content hashes; multiple album copies remain. Therefore an extracted
library is a derivative, not a complete replacement for the original Takeout ZIPs.

## Configure the destination

Create or select your own private S3 bucket and a new prefix for this migration.
Use credentials limited to that bucket/prefix. Supply credentials through the
interactive setup, never in shell commands, source files, or container images.
No Google API credentials are needed for Takeout import.

```bash
cd /workspaces/photo-copy
./setup.sh
./photo-copy config s3
```

Configuration is saved inside the container under `~/.config/photo-copy/`, not
in the checkout. Rebuilding/removing the container can remove that configuration.

For the archive backup and independent verification below, also run `rclone
config` and create an Amazon S3 remote named `migration` for the same bucket and
region. Configure it interactively with the same restricted credentials. This is
rclone's own configuration, separate from photo-copy's. The devcontainer includes
a system rclone; no repository tool binary is needed.

In the examples, replace `YOUR-BUCKET` and adjust the export path if mounted at
`/data/takeout`. `STANDARD` is explicit because photo-copy otherwise defaults to
`DEEP_ARCHIVE`. Keep this migration readable while verifying it; decide archival
storage policy separately after verification.

## Preserve the complete export

Back up the original ZIPs, including all their sidecars and unsupported formats,
under a separate S3 prefix. Preview first, then copy and verify:

```bash
rclone copy /home/developer/takeout-zips migration:YOUR-BUCKET/google-takeout/originals/ \
  --include '*.zip' --ignore-case --s3-storage-class STANDARD --dry-run

rclone copy /home/developer/takeout-zips migration:YOUR-BUCKET/google-takeout/originals/ \
  --include '*.zip' --ignore-case --s3-storage-class STANDARD

rclone check /home/developer/takeout-zips migration:YOUR-BUCKET/google-takeout/originals/ \
  --include '*.zip' --ignore-case --one-way --download
```

A successful content check establishes that the local ZIPs match their S3 copies;
it does not establish that Google exported your complete library. Confirm that
all download parts are present and that representative photos and videos exist.

## Extract and upload media

```bash
mkdir -p /home/developer/migration/media
./photo-copy google download \
  /home/developer/takeout-zips /home/developer/migration/media

# Trial: send at most 25 media files to the final migration prefix.
./photo-copy s3 upload /home/developer/migration/media \
  YOUR-BUCKET/google-takeout/media/ --storage-class STANDARD --limit 25

# After inspecting the trial, upload the remaining files.
./photo-copy s3 upload /home/developer/migration/media \
  YOUR-BUCKET/google-takeout/media/ --storage-class STANDARD
```

The normal import embeds metadata from matched sidecars into JPEG and MP4/MOV
files and restores filesystem dates. To preserve media bytes as exported, use
`--no-metadata` on `google download` into a **different, empty output directory**.
Do not switch import modes in the same output: the import log would skip files
already processed. Keep the original ZIPs either way.

Read the import and upload summaries and reports. Resolve every failed file and
metadata warning. Re-running the same import skips logged files; re-running the
S3 upload compares files and sends changed or missing ones. Do not use
`--date-range` for a complete migration: S3 filtering uses modification times,
which may differ from photo capture dates.

## Verify before considering deletion

Run a content check for the same supported media extensions photo-copy uploads:

```bash
rclone check /home/developer/migration/media \
  migration:YOUR-BUCKET/google-takeout/media/ \
  --include '*.{jpg,jpeg,png,tiff,tif,gif,heic,webp,mp4,mov,avi,mkv}' \
  --ignore-case --one-way --download
```

[rclone check](https://rclone.org/commands/rclone_check/) does not modify either
side. `--download` reads the S3 data to compare content, and `--one-way` checks that
all selected local files have matching destination files while allowing extra
remote files. Reading the whole library takes time and incurs applicable S3
request/data-transfer charges. The extension filter excludes import logs and
reports and follows [rclone's filter syntax](https://rclone.org/filtering/).

Require successful checks for both ZIPs and extracted media. Also download and
open representative photos and videos, including older files and long videos,
and check dates and album paths. Confirm completeness against the Google library
and retain a second independent backup. These instructions never delete the
Google library; plan deletion separately only after validating the migration.
