package db

import (
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Settings are server-wide values changed from the web UI (by the owner) that
// must survive a restart. They override the matching config file value: the
// config gives the starting value, the UI the current one.
//
// The table is created on first use rather than in schema.sql, so this file
// is all there is to it.
const settingsDDL = `CREATE TABLE IF NOT EXISTS settings (
    key        TEXT PRIMARY KEY,
    value      TEXT NOT NULL,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
)`

// SettingSlugLength is the length of new auto-generated slugs (3-16).
const SettingSlugLength = "slug_length"

func (d *DB) ensureSettings() error {
	_, err := d.Conn.Exec(settingsDDL)
	return err
}

// Setting returns a stored setting; ok is false when it was never set.
func (d *DB) Setting(key string) (value string, ok bool, err error) {
	if err := d.ensureSettings(); err != nil {
		return "", false, err
	}
	err = d.Conn.QueryRow("SELECT value FROM settings WHERE key = ?", key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return value, err == nil, err
}

// SetSetting stores a setting, replacing an earlier value.
func (d *DB) SetSetting(key, value string) error {
	if err := d.ensureSettings(); err != nil {
		return err
	}
	_, err := d.Conn.Exec(`INSERT INTO settings (key, value, updated_at) VALUES (?, ?, CURRENT_TIMESTAMP)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`, key, value)
	return err
}

// SlugLength returns the stored slug length; ok is false when the owner never
// changed it (or the stored value is unusable), so the config value applies.
func (d *DB) SlugLength() (n int, ok bool, err error) {
	v, ok, err := d.Setting(SettingSlugLength)
	if err != nil || !ok {
		return 0, false, err
	}
	n, convErr := strconv.Atoi(strings.TrimSpace(v))
	if convErr != nil || n < 3 || n > 16 {
		return 0, false, nil
	}
	return n, true, nil
}

// SetSlugLength stores the slug length; it must be 3 to 16.
func (d *DB) SetSlugLength(n int) error {
	if n < 3 || n > 16 {
		return fmt.Errorf("slug length %d is outside 3-16", n)
	}
	return d.SetSetting(SettingSlugLength, strconv.Itoa(n))
}
