-- SQLite Database Schema for Solis
-- Enables high-fidelity asset tracking and custom URL shortening

-- 0. Users. Every location, tag, item, link and found report belongs to one
-- user (user_id); user 1 is the owner and holds everything that existed
-- before there were users. Users are declared in config.toml ([[users]]) and
-- synced in at startup; nothing deletes them.
CREATE TABLE IF NOT EXISTS users (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    email               TEXT NOT NULL DEFAULT '' COLLATE NOCASE, -- '' only for the implicit owner of a config without [[users]]
    name                TEXT NOT NULL DEFAULT '',
    found_contact       TEXT NOT NULL DEFAULT '',  -- shown on this user's public item pages ('' = [found] contact)
    found_notify_to     TEXT NOT NULL DEFAULT '',  -- receives this user's found reports ('' = [found] notify_to)
    default_location_id INTEGER,                   -- this user's "Default Room"
    created_at          TEXT NOT NULL DEFAULT (datetime('now'))
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_users_email ON users(email COLLATE NOCASE) WHERE email != '';

-- Indexes on the user_id columns below are created in db.go, after older
-- databases have been given the column.

-- 1. Locations Table (Supports hierarchical locations via parent_id)
CREATE TABLE IF NOT EXISTS locations (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id         INTEGER NOT NULL DEFAULT 1,
    name            TEXT NOT NULL,
    slug            TEXT NOT NULL DEFAULT '',
    description     TEXT NOT NULL DEFAULT '',
    parent_id       INTEGER REFERENCES locations(id) ON DELETE SET NULL,
    image_path      TEXT NOT NULL DEFAULT '',
    grid_rows       INTEGER NOT NULL DEFAULT 0,     -- Container array height (0 = not a container array)
    grid_cols       INTEGER NOT NULL DEFAULT 0,     -- Container array width (0 = not a container array)
    grid_row        INTEGER,                        -- Drawer position (row) within parent container array
    grid_col        INTEGER,                        -- Drawer position (col) within parent container array
    color           TEXT NOT NULL DEFAULT '',       -- Drawer color code (hex)
    lifecycle_state TEXT NOT NULL DEFAULT 'active',
    created_at      TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at      TEXT NOT NULL DEFAULT (datetime('now'))
);

CREATE INDEX IF NOT EXISTS idx_locations_parent ON locations(parent_id);
CREATE UNIQUE INDEX IF NOT EXISTS idx_locations_slug ON locations(slug);

-- 2. Tags Table (Sleek labels for grouping items)
-- Names are unique per user (index idx_tags_user_name, made in db.go).
CREATE TABLE IF NOT EXISTS tags (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id         INTEGER NOT NULL DEFAULT 1,
    name            TEXT NOT NULL,
    color           TEXT NOT NULL DEFAULT '#e2e8f0', -- Hex code for pill color
    description     TEXT NOT NULL DEFAULT '',
    lifecycle_state TEXT NOT NULL DEFAULT 'active',
    created_at      TEXT NOT NULL DEFAULT (datetime('now'))
);

-- 3. Items Table (Asset entries with purchase records and JSON custom fields)
CREATE TABLE IF NOT EXISTS items (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id         INTEGER NOT NULL DEFAULT 1,
    name            TEXT NOT NULL,
    description     TEXT NOT NULL DEFAULT '',
    quantity        INTEGER NOT NULL DEFAULT 1,
    model_number    TEXT NOT NULL DEFAULT '',
    serial_number   TEXT NOT NULL DEFAULT '',
    status          TEXT NOT NULL DEFAULT 'In Use', -- 'In Use', 'In Storage', 'Borrowed', 'Lost', 'Disposed'
    location_id     INTEGER REFERENCES locations(id) ON DELETE SET NULL,
    purchase_price  REAL,                           -- Double/Real for financial values
    purchase_date   TEXT,                           -- ISO8601 date string (YYYY-MM-DD)
    birthday        TEXT,                           -- the day the item came into use, YYYY-MM-DD; shown to guests and printed on labels
    warranty_months INTEGER,
    supplier        TEXT NOT NULL DEFAULT '',
    custom_fields   TEXT NOT NULL DEFAULT '{}',     -- JSON text field containing arbitrary key-value custom metadata
    image_path      TEXT NOT NULL DEFAULT '',
    receipt_path    TEXT NOT NULL DEFAULT '',
    public_note     TEXT NOT NULL DEFAULT '',       -- shown to guests on the item's public page
    label_printed_at TEXT,                          -- UTC datetime of the last print on the label printer; NULL = never or cleared
    lifecycle_state TEXT NOT NULL DEFAULT 'active',
    created_at      TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at      TEXT NOT NULL DEFAULT (datetime('now'))
);

CREATE INDEX IF NOT EXISTS idx_items_location ON items(location_id);

-- 4. Item Tags Junction Table (Many-to-Many relationship)
CREATE TABLE IF NOT EXISTS item_tags (
    item_id INTEGER NOT NULL REFERENCES items(id) ON DELETE CASCADE,
    tag_id  INTEGER NOT NULL REFERENCES tags(id) ON DELETE CASCADE,
    PRIMARY KEY (item_id, tag_id)
);

-- 5. Links Table (Ported and enhanced from Glimmer)
-- Slugs are one global namespace (they are public URLs), whoever owns the link.
CREATE TABLE IF NOT EXISTS links (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id         INTEGER NOT NULL DEFAULT 1,
    slug            TEXT NOT NULL UNIQUE,
    url             TEXT NOT NULL,                       -- Redirect target (internal, e.g., '/items/12', or external)
    item_id         INTEGER REFERENCES items(id) ON DELETE CASCADE, -- Nullable; links specific assets to short URLs
    created_by      TEXT NOT NULL DEFAULT 'admin',
    clicks          INTEGER NOT NULL DEFAULT 0,
    lifecycle_state TEXT NOT NULL DEFAULT 'active',
    created_at      TEXT NOT NULL DEFAULT (datetime('now'))
);

CREATE INDEX IF NOT EXISTS idx_links_slug ON links(slug);
CREATE INDEX IF NOT EXISTS idx_links_item ON links(item_id);

-- "I found this item" reports submitted from an item's public page.
CREATE TABLE IF NOT EXISTS found_reports (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id      INTEGER NOT NULL DEFAULT 1,      -- the item's owner, who gets the report
    item_id      INTEGER REFERENCES items(id) ON DELETE SET NULL,
    item_name    TEXT NOT NULL DEFAULT '',
    slug         TEXT NOT NULL DEFAULT '',
    ip           TEXT NOT NULL DEFAULT '',
    ip_country   TEXT NOT NULL DEFAULT '',
    ip_region    TEXT NOT NULL DEFAULT '',
    ip_city      TEXT NOT NULL DEFAULT '',
    ip_lat       REAL,
    ip_lon       REAL,
    gps_lat      REAL,
    gps_lon      REAL,
    gps_accuracy REAL,
    phone        TEXT NOT NULL DEFAULT '',
    email        TEXT NOT NULL DEFAULT '',
    message      TEXT NOT NULL DEFAULT '',
    user_agent   TEXT NOT NULL DEFAULT '',
    emailed      INTEGER NOT NULL DEFAULT 0,
    created_at   TEXT NOT NULL DEFAULT (datetime('now'))
);

-- External short links (e.g. made by Glimmer) that item QR codes point to.
-- Owned through their item, like item_tags.
CREATE TABLE IF NOT EXISTS item_short_urls (
    item_id     INTEGER PRIMARY KEY REFERENCES items(id) ON DELETE CASCADE,
    remote_slug TEXT NOT NULL,
    short_url   TEXT NOT NULL,
    target_url  TEXT NOT NULL,
    created_at  TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at  TEXT NOT NULL DEFAULT (datetime('now'))
);
