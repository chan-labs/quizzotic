-- Which problem versions use which images (image:<id> in their Markdown).
-- Written in the same transaction as the version; deleting the problem releases
-- all of its rows. An image with a row here is never collected.
CREATE TABLE image_refs (
    image_id    TEXT COLLATE "C" NOT NULL REFERENCES images (id),
    problem_id  TEXT COLLATE "C" NOT NULL,
    version     INTEGER NOT NULL,
    PRIMARY KEY (problem_id, version, image_id),
    FOREIGN KEY (problem_id, version) REFERENCES problem_versions (problem_id, version)
);

CREATE INDEX image_refs_image ON image_refs (image_id);
