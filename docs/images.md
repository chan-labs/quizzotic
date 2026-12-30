# Images

Prompts, explanations and reference answers can show pictures. This page is for [running an instance with images](#running-an-instance) and for [adding them to problems](#adding-images-to-problems). The rules are in the [spec](spec.md#images).

## Running an instance

### What you need

A private S3-compatible bucket and an access key that can read and write objects in that bucket, and nothing more. Quizzotic only puts, gets and deletes objects, and serves them itself after checking the owner, so the bucket needs no public access or CORS rules. Garage and Cloudflare R2 are the two services Quizzotic is checked against.

Without a bucket, upload is off and everything else works.

The [Docker Compose example](../deploy/README.md) already runs a Garage bucket; you only need the steps below to use a different one.

### Garage

These commands are for your own [Garage](https://garagehq.deuxfleurs.fr/documentation/quick-start/) cluster, run where the `garage` command reaches it:

```sh
garage bucket create quizzotic
garage key create quizzotic                                # prints the key ID and secret
garage bucket allow --read --write quizzotic --key quizzotic
```

Then configure:

```yaml
images:
  bucket: "quizzotic"
  endpoint: "http://garage.example.com:3900"   # the S3 API address; no path
  region: "garage"                             # s3_region in garage.toml
  path_style: true
```

Set the two keys through the environment (below). Garage always accepts path-style requests; virtual-hosted requests need [`root_domain`](https://garagehq.deuxfleurs.fr/documentation/reference-manual/configuration/) and wildcard DNS.

### Cloudflare R2

1. In the Cloudflare dashboard, open **R2 object storage**. If the account has no R2 subscription yet, [complete the checkout](https://developers.cloudflare.com/r2/get-started/) first; see [pricing](https://developers.cloudflare.com/r2/pricing/).
2. Create a bucket. Leave [public access](https://developers.cloudflare.com/r2/buckets/public-buckets/) off.
3. Under **Account Details**, choose **Manage** next to **API Tokens**, then create an [API token](https://developers.cloudflare.com/r2/api/tokens/) with the **Object Read & Write** permission, scoped to that one bucket.
4. Copy the **Access Key ID** and **Secret Access Key**. The secret is shown once.
5. Configure, with your account ID in the endpoint:

   ```yaml
   images:
     bucket: "my-quizzotic-bucket"
     endpoint: "https://<account id>.r2.cloudflarestorage.com"
     region: "auto"
     path_style: true
   ```

A bucket created in a [jurisdiction](https://developers.cloudflare.com/r2/api/tokens/) has its own endpoint, for example `https://<account id>.eu.r2.cloudflarestorage.com`.

**Address style.** Cloudflare's [S3 compatibility page](https://developers.cloudflare.com/r2/api/s3/api/) gives the endpoint and the region `auto` but does not say which address styles work. Its examples show both: `…r2.cloudflarestorage.com/my-bucket/…` (path style) and `my-bucket.<account id>.r2.cloudflarestorage.com/…` (virtual-hosted) for [presigned URLs](https://developers.cloudflare.com/r2/api/s3/presigned-urls/), the [Java SDK example](https://developers.cloudflare.com/r2/examples/aws/aws-sdk-java/) turns path style on, and the [release notes](https://developers.cloudflare.com/r2/platform/release-notes/) (2022-05-16) record adding virtual-hosted style. Start with the default, `path_style: true`. If uploads fail although the bucket name, endpoint and key are right, try `false`.

### Settings

Each key in the `images` block can be set by its environment variable instead; set the two keys that way. The server refuses to start if `bucket` is set and the endpoint, region or either key is missing.

| Key | Environment variable | Default | Meaning |
| --- | --- | --- | --- |
| `bucket` | `QUIZZOTIC_IMAGES_BUCKET` | empty | Bucket name. Empty turns upload off. |
| `endpoint` | `QUIZZOTIC_IMAGES_ENDPOINT` | empty | `http` or `https` address of the S3 API: host and port only. |
| `region` | `QUIZZOTIC_IMAGES_REGION` | empty | Region used to sign requests. |
| `path_style` | `QUIZZOTIC_IMAGES_PATH_STYLE` | `true` | `true`: `<endpoint>/<bucket>`. `false`: `<bucket>.<endpoint host>`. |
| `prefix` | `QUIZZOTIC_IMAGES_PREFIX` | empty | Put in front of every object key exactly as written, so end it with `/`. It may not start with `/`. |
| `access_key_id` | `QUIZZOTIC_IMAGES_ACCESS_KEY_ID` | empty | |
| `secret_access_key` | `QUIZZOTIC_IMAGES_SECRET_ACCESS_KEY` | empty | |
| `max_bytes` | `QUIZZOTIC_IMAGES_MAX_BYTES` | `5242880` (5 MiB) | Largest image; at most `20971520` (20 MiB). |
| `quota_bytes` | `QUIZZOTIC_IMAGES_QUOTA_BYTES` | `524288000` (500 MiB) | Total per user. |

If a reverse proxy sits in front of Quizzotic, let it accept request bodies at least as large as `max_bytes`.

### Limits and quota

- PNG, JPEG, WebP or GIF, detected from the file's bytes.
- At most `max_bytes`, and 4,096 pixels on a side.
- A GIF may have up to 200 frames and 100 million pixels across them. Animated PNG and WebP are refused.
- Metadata such as EXIF location and comments is removed before the file is stored.
- An upload that would take a user over `quota_bytes` is refused. Lowering a limit removes nothing. Space is freed by deleting problems that use images.

### When the bucket is down or removed

| Situation | What happens |
| --- | --- |
| Bucket unreachable or refusing the key | Uploading and loading an image return 503. Pages show alt text and reviews carry on. The server log says why, for example `status 403 (AccessDenied)`. `/readyz` ignores the bucket. [Exporting](export.md#exporting) also returns 503, and `admin export` fails without writing. Importing an archive with picture files fails and commits no rows. |
| A file is missing from the bucket | That image returns 404 and is logged; the page shows its alt text. Uploading the same file again restores it. |
| No bucket configured, or the setting removed | Uploading and loading return 501 and cleanup pauses. Nothing is lost: restore the setting and the images are back. `GET /export` still answers 200 but lists every picture as missing. `admin export` lists them too and exits with status 1, and with `--out` that incomplete file replaces an earlier complete one, with a warning. Importing an archive with picture files needs a bucket or `--without-images`. |

On start the server contacts the bucket only to upload the pictures of new or changed [seed packs](seed-format.md). If that fails the pack is skipped with a warning and tried again at the next start.

### Cleanup

An image that no problem uses is deleted 72 hours after its upload (or the last repeat upload), or after the problem that used it was deleted. The job runs hourly, first an hour after start, so allow a little over 72 hours. Every version of a problem keeps its images, so editing a picture out of a problem does not free it. An upload that never finished is removed after an hour.

### One bucket or prefix per instance

Objects are stored as `<prefix><owner id>/<image id>`. Two instances with the same data, for example one restored from the other's export, would delete each other's files. Give each its own bucket or prefix.

### Moving to another bucket

1. Stop Quizzotic.
2. Copy every object, keeping its key, with any S3 tool. If you change `prefix`, rename the keys to match.
3. Change the `images` settings and start again.

### Backing up

The database says which images exist and the bucket holds the files, so back up both: the database first, then the bucket. Restoring a database without its bucket leaves alt text where the pictures were.

A [ZIP export](export.md) also holds pictures, but only one user's data, and it imports only into an empty instance, so it does not replace these backups on an instance with several users. Exports in the older JSON format (version 1) contain no pictures or picture records: problems imported from one can point at images that do not exist. The compose example's volumes are listed in [deploy/README.md](../deploy/README.md#volumes).

## Adding images to problems

A problem shows an uploaded image with `![alt text](image:<image id>)` in its prompt, explanation or reference answer. MCQ choices and rubric points are plain text. An image from any other URL appears as a link, not a picture.

### Alt text

Alt text is required. In a prompt it can be read **before** answering (by screen readers, and by everyone if the picture cannot load), so say what is drawn, not what it means.

| Question | Gives it away | Better |
| --- | --- | --- |
| Which column order is this? | An Ionic capital | A column top with two spiral scrolls |
| What does this curve show? | Forgetting over 30 days | A line falling steeply, then flattening, across 30 days |

Check the picture too: labels and captions inside it are visible. In a cloze prompt, a `{{blank}}` marker cannot go inside alt text. File names are never stored.

### In the web editor

In the problem editor, use **Add image** under the prompt, reference answer or explanation, or paste or drop a file into the box. Write the alt text, then choose **Insert image**. The controls appear only when the instance has a bucket.

### With the CLI

```sh
quizzotic login --server https://quizzotic.example.com
quizzotic images create --server https://quizzotic.example.com --file curve.png
```

The response has the image's `id`. Put `![alt text](image:<id>)` into the problem, in the editor or through `quizzotic problems create` and `problems edit`. `QUIZZOTIC_SERVER` or the [CLI config file](pocket-id.md#cli-config-file) saves repeating `--server`.

### Over MCP

Agents have an `images_create` tool that takes `{"data": "<base64>"}` and returns the `id`; `problems_create` then takes the Markdown. An agent writes the base64 out token by token, so this suits only small PNGs with few colors (under about 50 KB). An agent with a shell should upload the file instead:

```sh
quizzotic login --agent --server https://quizzotic.example.com   # once
quizzotic images create --agent --server https://quizzotic.example.com --file curve.png
```

Agents are told to create problems as drafts; publish them from the Drafts inbox to see them in review. To connect an agent, run `quizzotic mcp` as a stdio MCP server after the agent login, with `QUIZZOTIC_SERVER` set to your instance.
