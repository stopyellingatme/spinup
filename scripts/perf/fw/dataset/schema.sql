-- The neutral notes table of the framework benchmark (issue #85).
-- A framework that makes its own table with a migration maps its names in
-- its mapping file and sets "schema" to "framework". This file is for the
-- other frameworks. The table has no foreign key, so it needs no users table.
CREATE TABLE IF NOT EXISTS notes (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id    bigint      NOT NULL,
    title      text        NOT NULL,
    body       text        NOT NULL,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS notes_user_id_id_idx ON notes (user_id, id);
