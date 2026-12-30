# Docker Compose example: Quizzotic with Pocket ID and Garage

`docker-compose.yaml` runs the published image (`ghcr.io/chan-labs/quizzotic`), [Pocket ID](https://pocket-id.org) as the identity provider, [Garage](https://garagehq.deuxfleurs.fr) as the S3-compatible bucket for [images](../docs/images.md), and Caddy to terminate TLS for both. It is an example to adapt, not a hardened production manifest. All hosts here are placeholders (`example.com`).

## Upgrading from a version without images

The compose file now runs Garage. Before `docker compose up -d`, **add `GARAGE_ACCESS_KEY_ID`, `GARAGE_SECRET_ACCESS_KEY` and `GARAGE_RPC_SECRET` to your existing `.env`**, or Compose stops and asks for them. These commands print the values; keep your `.env` and add them to it:

```sh
echo "GK$(openssl rand -hex 16)"    # GARAGE_ACCESS_KEY_ID
openssl rand -hex 32                # GARAGE_SECRET_ACCESS_KEY
openssl rand -hex 32                # GARAGE_RPC_SECRET
```

Take the new `docker-compose.yaml` and `garage.toml` with it, then `docker compose pull`. If your `quizzotic.yaml` is the new sample, or you add `builtin:art-architecture` to `storage.seed`, the art pack is added to a one-user instance on its next start.

## Prerequisites

- Docker with Compose v2.
- Two DNS names pointing at this machine, with ports 80 and 443 reachable so Caddy can get certificates: one for Quizzotic (`QUIZZOTIC_HOST`) and one for Pocket ID (`POCKET_ID_HOST`). Web sign-in sets `Secure` cookies and passkeys need a secure origin, so use HTTPS.

## Setup

Quizzotic needs a Pocket ID client secret that only exists after Pocket ID is running, so bring the stack up in two passes.

1. Configure:

   ```sh
   cd deploy
   cp .env.example .env
   openssl rand -base64 32             # POCKET_ID_ENCRYPTION_KEY
   echo "GK$(openssl rand -hex 16)"    # GARAGE_ACCESS_KEY_ID
   openssl rand -hex 32                # GARAGE_SECRET_ACCESS_KEY
   openssl rand -hex 32                # GARAGE_RPC_SECRET
   ```

   Edit `.env`: set the two hosts, the encryption key and the three Garage values. `.env` is gitignored; never commit it.
2. Start the stack: `docker compose up -d`. Quizzotic starts but logs `web login disabled` because no client secret is set yet.
3. Open `https://<POCKET_ID_HOST>/setup` to create the first admin and register a passkey.
4. Register the OAuth clients by following [docs/pocket-id.md](../docs/pocket-id.md). For this example the web callback is `https://<QUIZZOTIC_HOST>/auth/callback`. Copy the `quizzotic-web` secret into `QUIZZOTIC_WEB_CLIENT_SECRET` in `.env`.
5. Apply it: `docker compose up -d`. Compose recreates Quizzotic with the secret.
6. Browse to `https://<QUIZZOTIC_HOST>/auth/login`; you are sent to Pocket ID and back.

### Audience requirement

Quizzotic accepts only access tokens whose `aud` matches one of `auth.issuers[0].audience`. Pocket ID sets a token's `aud` to the OAuth client ID, so list the client ID of every client you use there (placeholders in `quizzotic.yaml`), then verify as described in [docs/pocket-id.md](../docs/pocket-id.md) sections 2 and 4. Tokens with any other audience are rejected.

### Using other clients

`quizzotic.yaml` declares `quizzotic-web`, `quizzotic-cli` and `quizzotic-agent`. Add `quizzotic-headless` (and its `acts_for` subject) as described in [quizzotic.example.yaml](../quizzotic.example.yaml) if you need it.

## How configuration flows

`quizzotic.yaml` is mounted read-only at `/etc/quizzotic/quizzotic.yaml`. The compose file overrides three values from `.env` with `QUIZZOTIC_*` environment variables so the YAML and the proxy hosts cannot disagree: `server.public_url`, `auth.issuers[0].issuer` and the `quizzotic-web` secret. Edit `quizzotic.yaml` for anything else (scheduling, logging, more clients).

The issuer URL must be reachable from the Quizzotic container at the same URL browsers use. Caddy gets network aliases for both hostnames, so inside the compose network they resolve to Caddy.

## Image bucket

The `garage` service runs a single Garage node with `garage.toml`. On first start it creates the `quizzotic` bucket and the access key from your `.env` values; there is nothing to run by hand. It publishes no port, so only the compose network reaches it. It keeps one copy of the data on one disk: back up `garage-data` together with the database. Set the three values once: changing them later does not update what Garage has already created.

To use another S3-compatible service instead, replace the `QUIZZOTIC_IMAGES_*` variables in the compose file with [its settings](../docs/images.md), and remove the `garage` service and Quizzotic's `depends_on` entry for it.

## Volumes

| Volume | Holds | Back it up |
| --- | --- | --- |
| `quizzotic-data` | SQLite database at `/data/quizzotic.db` | Yes. [An export](#export-and-restore) is not a full backup. |
| `pocket-id-data` | Pocket ID database, keys, uploads | Yes, together with `POCKET_ID_ENCRYPTION_KEY`. |
| `garage-data` | Image bucket (objects and Garage metadata) | Yes. |
| `caddy-data` | Issued certificates | Optional. |

A one-shot `quizzotic-data-init` service makes `quizzotic-data` writable for the image's non-root user (numeric uid/gid 65532, so Kubernetes `runAsNonRoot` works without a `runAsUser` override). To use PostgreSQL instead, set `storage.url` to a `postgres://` or `postgresql://` URL and drop the volume.

## Export and restore

An [export](../docs/export.md) is a ZIP of one user's data, pictures included. To back up the whole instance, back up the volumes above.

The Quizzotic image has no shell, so send the archive through standard output and input. Keep the `-T`, which stops Compose allocating a terminal that could alter the file. In `deploy/`, with the stack running:

```sh
(umask 077 && docker compose run --rm -T quizzotic admin export \
  --config /etc/quizzotic/quizzotic.yaml > quizzotic-export.zip.part \
  && mv quizzotic-export.zip.part quizzotic-export.zip)
```

A failed or incomplete export stays in `quizzotic-export.zip.part`, and an earlier `quizzotic-export.zip` is left as it was. The file holds all of the user's data, so the `umask` keeps it readable by you alone. Add `--user <user id>` if there are several users.

To restore onto a new machine, keep the same Pocket ID: the export ties the user to its issuer and their ID there.

- Keep the old `.env`. It holds Pocket ID's encryption key and the client secret. `POCKET_ID_HOST` and `URL_SCHEME` must stay the same, because they form the issuer, and a new issuer gives a new, empty user.
- Restore the `pocket-id-data` volume before the first `docker compose up -d`.

Start the stack and, **before anyone signs in to Quizzotic**, run:

```sh
docker compose run --rm -T quizzotic admin import \
  --config /etc/quizzotic/quizzotic.yaml < quizzotic-export.zip
```

Import refuses an instance that already has a user.

If the old instance is still running and both would use the same bucket, give the new one its own bucket or prefix first ([why](../docs/images.md#one-bucket-or-prefix-per-instance)). Compose does not pass `QUIZZOTIC_IMAGES_PREFIX` through from `.env`, so setting it there does nothing: add it under the `quizzotic` service's `environment` in `docker-compose.yaml`, before the import, for example `QUIZZOTIC_IMAGES_PREFIX: restored/`.

Version 1 exports (plain JSON) carry no pictures, so problems imported from one can [point at missing images](../docs/export.md#format-versions).

## Time zone and first-run seeding

`scheduling.default_timezone` (default `America/New_York`, set in `quizzotic.yaml`) is the time zone for every user who has not set their own in Settings. You can change it at any time and restart; it moves those users' study-day boundary (the rollover hour is measured in it) but does not change users' own zones or any stored data.

The sample `quizzotic.yaml` lists the starter pack and `builtin:art-architecture`, which has pictures. A pack whose pictures cannot be uploaded (no bucket, a bucket error, the quota or a size limit) is skipped with a warning and tried again on the next start.

If `storage.seed` lists packs, they are applied on start only when the instance has exactly one user. A fresh instance has none until the first sign-in, so startup logs a warning and skips; seeding then runs on the next restart, or immediately with a one-shot container: `docker compose run --rm quizzotic admin seed builtin:fsrs-basics --config /etc/quizzotic/quizzotic.yaml --owner <user id>` (the image's entrypoint is `quizzotic`; `--owner` may be omitted while there is exactly one user).

## Health checks

The Quizzotic image is distroless: it has no shell or `curl`, so Compose cannot run a healthcheck inside it. The `quizzotic-health` service polls `http://quizzotic:8080/healthz` every 30 seconds, so `docker compose ps` shows it as `healthy`. `/readyz` additionally reports store and JWKS state.

## Image tags

`QUIZZOTIC_TAG` defaults to `latest`; pin a release version in production. The image must be public on GHCR (see [docs/releasing.md](../docs/releasing.md)). To test a locally built image set `QUIZZOTIC_IMAGE` and `QUIZZOTIC_TAG` in `.env` (after `mise run snapshot`, tag one of the built images).

## Local trial without public DNS

The stack needs HTTPS: Quizzotic refuses a plain-HTTP issuer anywhere but on a loopback host, so `URL_SCHEME=http` does not let you sign in. To try Quizzotic on your own machine, use `mise run dev` ([CONTRIBUTING.md](../CONTRIBUTING.md#run-it-locally)).
