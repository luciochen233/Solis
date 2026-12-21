package db

import (
	"database/sql"
	"fmt"
	"time"
)

type Item struct {
	ID             int64
	UserID         int64
	Name           string
	Description    string
	Quantity       int
	ModelNumber    string
	SerialNumber   string
	Status         string // 'In Use', 'In Storage', 'Borrowed', 'Lost', 'Disposed'
	LocationID     sql.NullInt64
	LocationName   sql.NullString
	PurchasePrice  sql.NullFloat64
	PurchaseDate   sql.NullString // ISO8601 YYYY-MM-DD
	Birthday       sql.NullString // YYYY-MM-DD; public: shown to guests and printed on labels
	WarrantyMonths sql.NullInt64
	Supplier       string
	CustomFields   string // JSON text
	ImagePath      string
	ReceiptPath    string
	PublicNote     string // shown to guests on the item's public "found" page
	LifecycleState string // 'active', 'archived', 'removed'
	CreatedAt      time.Time
	UpdatedAt      time.Time
	Tags           []Tag          // Loaded on demand
	ShortSlug      string         // Generated or loaded short URL slug
	LocationSlug   sql.NullString // Slug of assigned location
	LabelPrintedAt sql.NullString // UTC "YYYY-MM-DD HH:MM:SS" of the last print on the label printer; NULL = never (or cleared)
}

func (d *DB) CreateItem(uid int64, item *Item, tagIDs []int64) (*Item, error) {
	// Wrap in a SQLite transaction for safe consistency
	tx, err := d.Conn.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	if err := checkItemRefs(tx, uid, item.LocationID, tagIDs); err != nil {
		return nil, err
	}

	res, err := tx.Exec(`
		INSERT INTO items (
			user_id, name, description, quantity, model_number, serial_number, status, 
			location_id, purchase_price, purchase_date, warranty_months, supplier, 
			custom_fields, image_path, receipt_path, public_note, birthday
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		uid, item.Name, item.Description, item.Quantity, item.ModelNumber, item.SerialNumber, item.Status,
		item.LocationID, item.PurchasePrice, item.PurchaseDate, item.WarrantyMonths, item.Supplier,
		item.CustomFields, item.ImagePath, item.ReceiptPath, item.PublicNote, item.Birthday,
	)
	if err != nil {
		return nil, err
	}

	itemID, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	item.ID = itemID
	item.UserID = uid

	// Insert tag associations
	if len(tagIDs) > 0 {
		stmt, err := tx.Prepare("INSERT INTO item_tags (item_id, tag_id) VALUES (?, ?)")
		if err != nil {
			return nil, err
		}
		defer stmt.Close()

		for _, tagID := range tagIDs {
			_, err = stmt.Exec(item.ID, tagID)
			if err != nil {
				return nil, err
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}

	return item, nil
}

func (d *DB) GetItem(uid, id int64) (*Item, error) {
	row := d.Conn.QueryRow(`
		SELECT 
			i.id, i.name, i.description, i.quantity, i.model_number, i.serial_number, i.status, 
			i.location_id, l.name AS location_name, i.purchase_price, i.purchase_date, i.warranty_months, 
			i.supplier, i.custom_fields, i.image_path, i.receipt_path, i.created_at, i.updated_at,
			COALESCE(lk.slug, '') AS short_slug, i.lifecycle_state, l.slug AS location_slug, i.public_note, i.birthday, i.user_id, i.label_printed_at
		FROM items i
		LEFT JOIN locations l ON i.location_id = l.id AND l.user_id = i.user_id
		LEFT JOIN links lk ON lk.item_id = i.id
		WHERE i.id = ? AND i.user_id = ?`,
		id, uid,
	)

	item, err := scanItem(row)
	if err != nil {
		return nil, err
	}

	// Load tags for this item
	tags, err := d.getItemTags(uid, item.ID)
	if err != nil {
		return nil, err
	}
	item.Tags = d.arrangeTags(item.LocationName.String, tags)

	return item, nil
}

func (d *DB) UpdateItem(uid int64, item *Item, tagIDs []int64) error {
	tx, err := d.Conn.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if err := checkItemRefs(tx, uid, item.LocationID, tagIDs); err != nil {
		return err
	}

	res, err := tx.Exec(`
		UPDATE items SET 
			name = ?, description = ?, quantity = ?, model_number = ?, serial_number = ?, status = ?, 
			location_id = ?, purchase_price = ?, purchase_date = ?, warranty_months = ?, supplier = ?, 
			custom_fields = ?, image_path = ?, receipt_path = ?, public_note = ?, birthday = ?, updated_at = datetime('now') 
		WHERE id = ? AND user_id = ?`,
		item.Name, item.Description, item.Quantity, item.ModelNumber, item.SerialNumber, item.Status,
		item.LocationID, item.PurchasePrice, item.PurchaseDate, item.WarrantyMonths, item.Supplier,
		item.CustomFields, item.ImagePath, item.ReceiptPath, item.PublicNote, item.Birthday, item.ID, uid,
	)
	if err != nil {
		return err
	}
	if err := oneRow(res); err != nil {
		return err
	}

	// Rebuild tag associations
	_, err = tx.Exec("DELETE FROM item_tags WHERE item_id = ?", item.ID)
	if err != nil {
		return err
	}

	if len(tagIDs) > 0 {
		stmt, err := tx.Prepare("INSERT INTO item_tags (item_id, tag_id) VALUES (?, ?)")
		if err != nil {
			return err
		}
		defer stmt.Close()

		for _, tagID := range tagIDs {
			_, err = stmt.Exec(item.ID, tagID)
			if err != nil {
				return err
			}
		}
	}

	return tx.Commit()
}

func (d *DB) DeleteItem(uid, id int64) error {
	tx, err := d.Conn.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRow("SELECT COUNT(*) FROM items WHERE id = ? AND user_id = ?", id, uid).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	// Foreign keys may be off on this connection, so the rows that hang off
	// an item are removed here rather than left to ON DELETE CASCADE.
	for _, stmt := range []string{
		"DELETE FROM item_tags WHERE item_id = ?",
		"DELETE FROM item_short_urls WHERE item_id = ?",
		"DELETE FROM links WHERE item_id = ?",
		"UPDATE found_reports SET item_id = NULL WHERE item_id = ?",
		"DELETE FROM items WHERE id = ?",
	} {
		if _, err := tx.Exec(stmt, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (d *DB) setItemState(uid, id int64, state string) error {
	res, err := d.Conn.Exec("UPDATE items SET lifecycle_state = ?, updated_at = datetime('now') WHERE id = ? AND user_id = ?", state, id, uid)
	if err != nil {
		return err
	}
	return oneRow(res)
}

func (d *DB) SoftRemoveItem(uid, id int64) error { return d.setItemState(uid, id, "removed") }

func (d *DB) ArchiveItem(uid, id int64) error { return d.setItemState(uid, id, "archived") }

func (d *DB) RestoreItem(uid, id int64) error { return d.setItemState(uid, id, "active") }

func (d *DB) ListItems(uid int64, showRemoved bool) ([]Item, error) {
	query := `
		SELECT 
			i.id, i.name, i.description, i.quantity, i.model_number, i.serial_number, i.status, 
			i.location_id, l.name AS location_name, i.purchase_price, i.purchase_date, i.warranty_months, 
			i.supplier, i.custom_fields, i.image_path, i.receipt_path, i.created_at, i.updated_at,
			COALESCE(lk.slug, '') AS short_slug, i.lifecycle_state, l.slug AS location_slug, i.public_note, i.birthday, i.user_id, i.label_printed_at
		FROM items i
		LEFT JOIN locations l ON i.location_id = l.id AND l.user_id = i.user_id
		LEFT JOIN links lk ON lk.item_id = i.id
		WHERE i.user_id = ?
	`
	if !showRemoved {
		query += " AND i.lifecycle_state != 'removed'"
	}
	query += " ORDER BY CASE i.lifecycle_state WHEN 'archived' THEN 1 WHEN 'removed' THEN 2 ELSE 0 END, i.id DESC"

	rows, err := d.Conn.Query(query, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var items []Item
	var itemIDs []int64
	for rows.Next() {
		item, err := scanItem(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, *item)
		itemIDs = append(itemIDs, item.ID)
	}

	if len(items) == 0 {
		return items, nil
	}

	// Bulk load tags to avoid N+1 queries
	tagMap, err := d.getBulkItemTags(uid, itemIDs)
	if err != nil {
		return nil, err
	}

	// Map tags to items
	for idx, item := range items {
		locName := ""
		if item.LocationName.Valid {
			locName = item.LocationName.String
		}
		if tags, exists := tagMap[item.ID]; exists {
			items[idx].Tags = d.arrangeTags(locName, tags)
		} else {
			items[idx].Tags = d.arrangeTags(locName, []Tag{})
		}
	}

	return items, nil
}

func (d *DB) getItemTags(uid, itemID int64) ([]Tag, error) {
	rows, err := d.Conn.Query(`
		SELECT t.id, t.name, t.color, t.description 
		FROM item_tags it
		JOIN tags t ON it.tag_id = t.id AND t.user_id = ?
		WHERE it.item_id = ?`,
		uid, itemID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var tags []Tag
	for rows.Next() {
		var t Tag
		if err := rows.Scan(&t.ID, &t.Name, &t.Color, &t.Description); err != nil {
			return nil, err
		}
		tags = append(tags, t)
	}
	return tags, rows.Err()
}

func (d *DB) getBulkItemTags(uid int64, itemIDs []int64) (map[int64][]Tag, error) {
	tagMap := make(map[int64][]Tag)
	if len(itemIDs) == 0 {
		return tagMap, nil
	}

	// Dynamic IN clause building for pure SQL safely (itemIDs are system-generated int64 values)
	inClause := ""
	for i, id := range itemIDs {
		if i > 0 {
			inClause += ","
		}
		inClause += fmt.Sprintf("%d", id)
	}

	query := fmt.Sprintf(`
		SELECT it.item_id, t.id, t.name, t.color, t.description 
		FROM item_tags it
		JOIN tags t ON it.tag_id = t.id AND t.user_id = ?
		WHERE it.item_id IN (%s)`, inClause)

	rows, err := d.Conn.Query(query, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var itemID int64
		var t Tag
		if err := rows.Scan(&itemID, &t.ID, &t.Name, &t.Color, &t.Description); err != nil {
			return nil, err
		}
		tagMap[itemID] = append(tagMap[itemID], t)
	}

	return tagMap, rows.Err()
}

func scanItem(row interface {
	Scan(dest ...any) error
}) (*Item, error) {
	var i Item
	var created, updated string
	var locID sql.NullInt64
	var locName sql.NullString
	var price sql.NullFloat64
	var date sql.NullString
	var warranty sql.NullInt64
	var locSlug sql.NullString

	err := row.Scan(
		&i.ID, &i.Name, &i.Description, &i.Quantity, &i.ModelNumber, &i.SerialNumber, &i.Status,
		&locID, &locName, &price, &date, &warranty, &i.Supplier, &i.CustomFields, &i.ImagePath,
		&i.ReceiptPath, &created, &updated, &i.ShortSlug, &i.LifecycleState, &locSlug, &i.PublicNote, &i.Birthday, &i.UserID, &i.LabelPrintedAt,
	)
	if err != nil {
		return nil, err
	}

	i.LocationID = locID
	i.LocationName = locName
	i.PurchasePrice = price
	i.PurchaseDate = date
	i.WarrantyMonths = warranty
	i.LocationSlug = locSlug
	i.CreatedAt, _ = time.Parse("2006-01-02 15:04:05", created)
	i.UpdatedAt, _ = time.Parse("2006-01-02 15:04:05", updated)

	return &i, nil
}

func (d *DB) arrangeTags(roomName string, tags []Tag) []Tag {
	return tags
}

// GetLastUsedLocationID returns the location ID of the user's most recently
// created/added item. If they have no items or none with a location, it is
// their Default Room.
func (d *DB) GetLastUsedLocationID(uid int64) (int64, error) {
	var locID int64
	err := d.Conn.QueryRow(`SELECT i.location_id FROM items i JOIN locations l ON l.id = i.location_id AND l.user_id = i.user_id
		WHERE i.user_id = ? ORDER BY i.id DESC LIMIT 1`, uid).Scan(&locID)
	if err != nil {
		if err == sql.ErrNoRows {
			return d.DefaultLocationID(uid), nil
		}
		return 0, err
	}
	return locID, nil
}

// DefaultLocationID returns the user's Default Room.
func (d *DB) DefaultLocationID(uid int64) int64 {
	return d.defaultLocationID(uid)
}

func (d *DB) ListItemsByLocation(uid, locID int64, showRemoved bool) ([]Item, error) {
	query := `
		SELECT 
			i.id, i.name, i.description, i.quantity, i.model_number, i.serial_number, i.status, 
			i.location_id, l.name AS location_name, i.purchase_price, i.purchase_date, i.warranty_months, 
			i.supplier, i.custom_fields, i.image_path, i.receipt_path, i.created_at, i.updated_at,
			COALESCE(lk.slug, '') AS short_slug, i.lifecycle_state, l.slug AS location_slug, i.public_note, i.birthday, i.user_id, i.label_printed_at
		FROM items i
		LEFT JOIN locations l ON i.location_id = l.id AND l.user_id = i.user_id
		LEFT JOIN links lk ON lk.item_id = i.id
		WHERE i.location_id = ? AND i.user_id = ?
	`
	if !showRemoved {
		query += " AND i.lifecycle_state != 'removed'"
	}
	query += " ORDER BY CASE i.lifecycle_state WHEN 'archived' THEN 1 WHEN 'removed' THEN 2 ELSE 0 END, i.id DESC"

	rows, err := d.Conn.Query(query, locID, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var items []Item
	var itemIDs []int64
	for rows.Next() {
		item, err := scanItem(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, *item)
		itemIDs = append(itemIDs, item.ID)
	}

	if len(items) == 0 {
		return items, nil
	}

	// Bulk load tags to avoid N+1 queries
	tagMap, err := d.getBulkItemTags(uid, itemIDs)
	if err != nil {
		return nil, err
	}

	// Map tags to items
	for idx, item := range items {
		locNameStr := ""
		if item.LocationName.Valid {
			locNameStr = item.LocationName.String
		}
		if tags, exists := tagMap[item.ID]; exists {
			items[idx].Tags = d.arrangeTags(locNameStr, tags)
		} else {
			items[idx].Tags = d.arrangeTags(locNameStr, []Tag{})
		}
	}

	return items, nil
}

func (d *DB) MoveItemLocation(uid, itemID, newLocID int64) error {
	if err := checkItemRefs(d.Conn, uid, sql.NullInt64{Int64: newLocID, Valid: true}, nil); err != nil {
		return err
	}
	res, err := d.Conn.Exec("UPDATE items SET location_id = ?, updated_at = datetime('now') WHERE id = ? AND user_id = ?", newLocID, itemID, uid)
	if err != nil {
		return err
	}
	return oneRow(res)
}

// ErrNotYours is returned when a write would link a user's row to a
// location, tag or item that is not theirs. It is sql.ErrNoRows itself, so
// every caller shows it exactly like a missing row: nobody learns that the
// other user's row exists.
var ErrNotYours = sql.ErrNoRows

// checkItemRefs makes sure an item's location and tags belong to uid.
func checkItemRefs(x execer, uid int64, locID sql.NullInt64, tagIDs []int64) error {
	if locID.Valid {
		if !owns(x, "locations", uid, locID.Int64) {
			return ErrNotYours
		}
	}
	for _, tagID := range tagIDs {
		if !owns(x, "tags", uid, tagID) {
			return ErrNotYours
		}
	}
	return nil
}

// owns reports whether row id of table (a constant) belongs to uid.
func owns(x execer, table string, uid, id int64) bool {
	var n int
	if err := x.QueryRow("SELECT COUNT(*) FROM "+table+" WHERE id = ? AND user_id = ?", id, uid).Scan(&n); err != nil {
		return false
	}
	return n > 0
}

// oneRow turns an UPDATE or DELETE that matched nothing into sql.ErrNoRows.
func oneRow(res sql.Result) error {
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}
