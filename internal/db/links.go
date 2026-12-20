package db

import (
	"database/sql"
	"time"
)

type Link struct {
	ID             int64
	UserID         int64
	Slug           string
	URL            string
	ItemID         sql.NullInt64
	CreatedBy      string
	Clicks         int64
	LifecycleState string // 'active', 'archived', 'removed'
	CreatedAt      time.Time
}

const linkColumns = "id, slug, url, item_id, created_by, clicks, lifecycle_state, created_at, user_id"

// CreateLink adds a link owned by uid. An item link must point at one of the
// user's own items. Slugs are one namespace for all users (they are public
// URLs), so a slug another user has is refused by the UNIQUE constraint.
func (d *DB) CreateLink(uid int64, slug, url, createdBy string, itemID sql.NullInt64) (*Link, error) {
	if itemID.Valid && !owns(d.Conn, "items", uid, itemID.Int64) {
		return nil, ErrNotYours
	}
	res, err := d.Conn.Exec(
		"INSERT INTO links (user_id, slug, url, created_by, item_id) VALUES (?, ?, ?, ?, ?)",
		uid, slug, url, createdBy, itemID,
	)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return &Link{
		ID:        id,
		UserID:    uid,
		Slug:      slug,
		URL:       url,
		ItemID:    itemID,
		CreatedBy: createdBy,
		CreatedAt: time.Now(),
	}, nil
}

// PublicLinkBySlug finds a link by its slug, whoever owns it: slugs are
// public URLs. Only the public pages (/s/, item pages, found reports) use
// it; they read Link.UserID and go on with that user's scoped methods.
func (d *DB) PublicLinkBySlug(slug string) (*Link, error) {
	row := d.Conn.QueryRow("SELECT "+linkColumns+" FROM links WHERE slug = ?", slug)
	return scanLink(row)
}

// GetLinkBySlug finds one of the user's links by slug.
func (d *DB) GetLinkBySlug(uid int64, slug string) (*Link, error) {
	row := d.Conn.QueryRow("SELECT "+linkColumns+" FROM links WHERE slug = ? AND user_id = ?", slug, uid)
	return scanLink(row)
}

func (d *DB) GetLink(uid, id int64) (*Link, error) {
	row := d.Conn.QueryRow("SELECT "+linkColumns+" FROM links WHERE id = ? AND user_id = ?", id, uid)
	return scanLink(row)
}

func (d *DB) GetLinkByItemID(uid, itemID int64) (*Link, error) {
	row := d.Conn.QueryRow("SELECT "+linkColumns+" FROM links WHERE item_id = ? AND user_id = ?", itemID, uid)
	return scanLink(row)
}

// IncrementLinkClicks counts a visit to a public short link.
func (d *DB) IncrementLinkClicks(slug string) error {
	_, err := d.Conn.Exec("UPDATE links SET clicks = clicks + 1 WHERE slug = ?", slug)
	return err
}

func (d *DB) setLinkState(uid, id int64, state string) error {
	res, err := d.Conn.Exec("UPDATE links SET lifecycle_state = ? WHERE id = ? AND user_id = ?", state, id, uid)
	if err != nil {
		return err
	}
	return oneRow(res)
}

func (d *DB) SoftRemoveLink(uid, id int64) error { return d.setLinkState(uid, id, "removed") }

func (d *DB) ArchiveLink(uid, id int64) error { return d.setLinkState(uid, id, "archived") }

func (d *DB) RestoreLink(uid, id int64) error { return d.setLinkState(uid, id, "active") }

func (d *DB) ListLinks(uid int64, showRemoved bool) ([]Link, error) {
	query := "SELECT " + linkColumns + " FROM links WHERE user_id = ?"
	if !showRemoved {
		query += " AND lifecycle_state != 'removed'"
	}
	query += " ORDER BY CASE lifecycle_state WHEN 'archived' THEN 1 WHEN 'removed' THEN 2 ELSE 0 END, id DESC"

	rows, err := d.Conn.Query(query, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var links []Link
	for rows.Next() {
		l, err := scanLink(rows)
		if err != nil {
			return nil, err
		}
		links = append(links, *l)
	}
	return links, rows.Err()
}

func (d *DB) DeleteLink(uid, id int64) error {
	res, err := d.Conn.Exec("DELETE FROM links WHERE id = ? AND user_id = ?", id, uid)
	if err != nil {
		return err
	}
	return oneRow(res)
}

func (d *DB) UpdateLink(uid, id int64, slug, url string) error {
	res, err := d.Conn.Exec("UPDATE links SET slug = ?, url = ? WHERE id = ? AND user_id = ?", slug, url, id, uid)
	if err != nil {
		return err
	}
	return oneRow(res)
}

// SlugExists reports whether any link, of any user, has the slug: the
// namespace is shared because slugs are public URLs.
func (d *DB) SlugExists(slug string) (bool, error) {
	var count int
	err := d.Conn.QueryRow("SELECT COUNT(*) FROM links WHERE slug = ?", slug).Scan(&count)
	return count > 0, err
}

// SlugTakenByOther reports whether a link other than id (of any user) has the slug.
func (d *DB) SlugTakenByOther(slug string, id int64) (bool, error) {
	var count int
	err := d.Conn.QueryRow("SELECT COUNT(*) FROM links WHERE slug = ? AND id != ?", slug, id).Scan(&count)
	return count > 0, err
}

func scanLink(row interface {
	Scan(dest ...any) error
}) (*Link, error) {
	var l Link
	var ts string
	if err := row.Scan(&l.ID, &l.Slug, &l.URL, &l.ItemID, &l.CreatedBy, &l.Clicks, &l.LifecycleState, &ts, &l.UserID); err != nil {
		return nil, err
	}
	l.CreatedAt, _ = time.Parse("2006-01-02 15:04:05", ts)
	return &l, nil
}
