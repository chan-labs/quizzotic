-- Uploaded images. The file is in the bucket under <owner id>/<image id>; the
-- row decides what exists. A row is pending until the bucket write succeeds.
-- unreferenced_since starts the grace period: it is set by every upload of the
-- file and by the release of the last reference, and only matters while nothing
-- references the image. At most one image per owner and hash is not being
-- deleted, so a repeat upload reuses it and an image being deleted does not.
CREATE TABLE images (
    id                    TEXT COLLATE "C" PRIMARY KEY,
    owner_id              TEXT COLLATE "C" NOT NULL REFERENCES users (id),
    sha256                TEXT NOT NULL,
    media_type            TEXT NOT NULL CHECK (media_type IN ('image/png', 'image/jpeg', 'image/webp', 'image/gif')),
    bytes                 BIGINT NOT NULL CHECK (bytes > 0),
    width                 INTEGER NOT NULL CHECK (width > 0),
    height                INTEGER NOT NULL CHECK (height > 0),
    frames                INTEGER NOT NULL CHECK (frames > 0),
    state                 TEXT NOT NULL CHECK (state IN ('pending', 'ready', 'deleting')),
    unreferenced_since    TIMESTAMPTZ NOT NULL,
    created_by_kind       TEXT NOT NULL CHECK (created_by_kind IN ('human', 'agent', 'system')),
    created_by_user_id    TEXT NOT NULL DEFAULT '',
    created_by_client_id  TEXT NOT NULL DEFAULT '',
    created_at            TIMESTAMPTZ NOT NULL
);

CREATE UNIQUE INDEX images_owner_sha256 ON images (owner_id, sha256) WHERE state <> 'deleting';
CREATE INDEX images_owner ON images (owner_id, id);
