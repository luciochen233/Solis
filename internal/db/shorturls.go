package db

// ItemShortURL records the external short link (for example one made by
// Glimmer) that an item's QR code points to.
type ItemShortURL struct {
	ItemID     int64
	RemoteSlug string // the link's slug at the external service
	ShortURL   string // what the QR code encodes
	TargetURL  string // where the external link redirects (this server's /s/<slug>)
}

// GetItemShortURL returns the short link of one of the user's items. Rows
// of item_short_urls belong to the user who owns the item.
func (d *DB) GetItemShortURL(uid, itemID int64) (*ItemShortURL, error) {
	var s ItemShortURL
	err := d.Conn.QueryRow(`SELECT su.item_id, su.remote_slug, su.short_url, su.target_url FROM item_short_urls su
		JOIN items i ON i.id = su.item_id AND i.user_id = ? WHERE su.item_id = ?`, uid, itemID).
		Scan(&s.ItemID, &s.RemoteSlug, &s.ShortURL, &s.TargetURL)
	if err != nil {
		return nil, err
	}
	return &s, nil
}

func (d *DB) SetItemShortURL(uid int64, s *ItemShortURL) error {
	if !owns(d.Conn, "items", uid, s.ItemID) {
		return ErrNotYours
	}
	_, err := d.Conn.Exec(`
		INSERT INTO item_short_urls (item_id, remote_slug, short_url, target_url) VALUES (?, ?, ?, ?)
		ON CONFLICT(item_id) DO UPDATE SET remote_slug = excluded.remote_slug, short_url = excluded.short_url,
			target_url = excluded.target_url, updated_at = datetime('now')`,
		s.ItemID, s.RemoteSlug, s.ShortURL, s.TargetURL)
	return err
}

func (d *DB) DeleteItemShortURL(uid, itemID int64) error {
	_, err := d.Conn.Exec("DELETE FROM item_short_urls WHERE item_id = ? AND item_id IN (SELECT id FROM items WHERE user_id = ?)", itemID, uid)
	return err
}
