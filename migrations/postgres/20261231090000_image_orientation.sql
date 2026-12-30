-- The EXIF orientation value kept in the file (1 to 8): pages set an image's
-- width and height, and 5 to 8 swap them. 0 is unknown, for rows stored before
-- it was recorded.
ALTER TABLE images ADD COLUMN orientation INTEGER NOT NULL DEFAULT 0 CHECK (orientation BETWEEN 0 AND 8);
