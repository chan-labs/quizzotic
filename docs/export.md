# Export and import

Self-hosters need a way out, and a way between databases. `quizzotic admin
export` and `GET /api/v1/export` dump everything one user owns as a ZIP
archive; `quizzotic admin import` restores it into an empty instance.

```
quizzotic admin export --user <user id> --out backup.zip    # --user optional on a one-user instance
quizzotic admin import --in backup.zip                      # into an empty database
```

## Changed: the export is a ZIP archive, not a JSON file

Format version 1 was one JSON document, served as `application/json`. Version 2
is a ZIP archive (`application/zip`), with or without an image bucket. An
`admin export --out backup.json` still writes to that name, but the file is now
a ZIP, so give it a `.zip` name. A script that reads the export as JSON has to
take `export.json` out of the archive first:

```
(umask 077 && curl -fsS -H "Authorization: Bearer $TOKEN" -o export.zip.part \
  https://quizzotic.example.com/api/v1/export && mv export.zip.part export.zip)
unzip -p export.zip export.json | jq '.counts'

quizzotic admin export | python3 -c 'import io,sys,zipfile; sys.stdout.buffer.write(zipfile.ZipFile(io.BytesIO(sys.stdin.buffer.read())).read("export.json"))'
```

`export.json` is the version 1 document with `"version": 2` and two more tables,
`images` and `image_refs`. An extracted `export.json` cannot be imported by
itself: give `admin import` the whole ZIP. Version 1 files still import.

A pipe such as the one above hides the exit status of `admin export`, which is
1 when image files are missing from the archive. Write to a file with `--out`
and check the status first, or set `pipefail` in the shell.

## What is in the archive

| Entry | Content |
| --- | --- |
| `export.json` | The rows, read from one database snapshot |
| `images/<image id>` | The image files |
| `missing.json` | `{"missing": [{"image_id": "...", "reason": "..."}]}`, empty in a complete export |

```json
{"format":"quizzotic-export","version":2,"user_id":"...",
 "tables":{"users":[...],"identities":[...],"problems":[...],...},
 "counts":{"attempts":1234,...}}
```

Tables, in dependency order: `users` (including scheduling overrides),
`identities`, `problems`, `problem_versions`, `tags`, `tag_aliases`,
`problem_tags`, `tag_operations` (payloads, before-snapshots, who decided and
who reverted), `quizzes`, `quiz_items`, `seed_keys`, `review_sessions`,
`review_session_items`, `attempts`, `images` and `image_refs`. Each row is an
object of column name to value; IDs are preserved; times are RFC 3339 UTC; JSON
columns are embedded JSON with sorted keys. `counts` comes last so a truncated
or edited file is detected.

Not exported, because they are rebuilt or ephemeral: cards, tag mastery and
mastery snapshots, web sessions, login state and idempotency keys. A mastery
history rebuilt on import is replayed from the attempt log, so it can differ
from the history the daily job wrote. Images that are still uploading or are
being deleted are left out.

The same data always exports to the same `export.json`, whichever backend holds
it: export from SQLite, import into Postgres, export again, and the two are
identical. Timestamps keep microseconds; SQLite stores milliseconds, so
Postgres data with finer timestamps loses the sub-millisecond part when moved
to SQLite.

## Exporting

The commands take `--config` or `--storage-url`, like `admin migrate`. With the
Docker Compose example, [deploy/README.md](../deploy/README.md#export-and-restore)
gives the commands. With
`--storage-url` the config file is not read, so the bucket settings come from
the environment: `QUIZZOTIC_IMAGES_BUCKET`, `_ENDPOINT`, `_REGION`,
`_PATH_STYLE`, `_PREFIX`, `_ACCESS_KEY_ID` and `_SECRET_ACCESS_KEY`. The export
changes nothing. If the bucket refuses a read, the export may delete the key
`<owner id>/export-probe`, which never holds a file, to tell a refusal from an
outage.

A file that cannot be included is listed in `missing.json` with a reason:
`not_found` (not in the bucket, for example collected while the export ran),
`damaged` (not the file the row describes), `unreadable` (the bucket did not
deliver it) or `no_bucket` (none is configured). `admin export` then keeps the
archive, prints a warning and exits with status 1. The warning names the file,
and says when an earlier one was replaced.

`--out` is written through a temporary file in the same directory, which needs
to be writable, and takes the name only when the archive is finished. A failed
export, including a bucket that is unreachable at the start, leaves an existing
file as it was.

The HTTP form needs the `admin` scope, which agent clients never hold, and
exports the caller's own data. It answers 200 even when files are missing, so
check `missing.json`. It answers 503 when the bucket is unreachable at the
start, or when too many exports are running (one per user, four per server). A
download that fails part way is aborted and is not a readable ZIP. An export is
also aborted after one hour or when the client takes no data for two minutes;
use the command line for one that needs longer.

Both forms stream: rows are read a page at a time and image files pass through
one at a time, so memory does not grow with the data. They need room in the
temporary directory (`TMPDIR`, default `/tmp`) for `export.json` and one image.

## Importing

`admin import` migrates the schema first, refuses an instance that already has
any user (and then changes nothing), writes the rows in one transaction (a bad
file leaves the instance empty) and finally rebuilds cards, tag mastery and
mastery history from the imported attempt log, the same code as
`quizzotic admin rebuild`. It tells a version 2 archive from a version 1
document by its content, and takes either from `--in` or standard input. An
archive on a pipe is first copied to the temporary directory.

Image files are checked before anything is written: each must have the recorded
size, hash, type and dimensions and pass the same checks as an upload. The size
limit and quota are not applied. The files are then written to the importing
instance's bucket, under its prefix, before the rows are committed. A failed
import can leave files there, which a rerun overwrites.

The user signs in to the new instance through the same identity provider: the
export holds their identities (issuer and subject), and a sign-in with any other
creates a new, empty user.

An archive with image files needs a bucket. Without one, the import is refused
before anything is written; `--without-images` restores the rows and leaves the
files out. An image whose file is missing or was left out shows its alt text
until the same file is uploaded again, which restores that image. Its file can
be found in another archive as `images/<image id>`.

**Give the new instance its own bucket or prefix.** Two instances with the same
data and the same bucket would delete each other's files.

**Old unreferenced images go soon after an import.** Rows are restored as
stored, including when an image was last referenced. One that nothing
references, and whose 72-hour grace period had already passed, is removed at the
next garbage collection run. Referenced images are never removed.

## Format versions

`version` is 2. An importer refuses any version it does not know. A change that
adds to the exported data bumps it, and the importer for the new version reads
the old ones.

A version 1 export carries no pictures and no picture records, so problems
imported from one can point at images that do not exist. They show their alt
text, and uploading the file again does not reconnect it, because an upload gets
a new ID: edit the problem and put the new ID in place of the old one. If the
old instance is still running, export from it again with a release that writes
version 2, and import that into a fresh, empty instance: the one that imported
the version 1 file already has a user, so it refuses another import.
