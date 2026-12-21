package db

import "database/sql"

// BoardItem is one item as the home page's board shows it: only the columns
// the board needs, so the page loads in a fixed number of queries.
type BoardItem struct {
	ID             int64
	Name           string
	ModelNumber    string
	SerialNumber   string
	Status         string
	Quantity       int
	LocationID     sql.NullInt64
	ImagePath      string
	Birthday       sql.NullString
	LifecycleState string // active or archived (removed items are not loaded)
	ShortSlug      string // the item's short link ("" when it has none yet)
	TagIDs         []int64
	TagNames       []string
}

// BoardItems returns the user's items that are not removed, with their tags,
// in two queries (items with their link, then every item–tag pair).
func (d *DB) BoardItems(uid int64) ([]BoardItem, error) {
	rows, err := d.Conn.Query(`
		SELECT i.id, i.name, i.model_number, i.serial_number, i.status, i.quantity, i.location_id,
		       i.image_path, i.birthday, i.lifecycle_state, COALESCE(lk.slug, '')
		FROM items i
		LEFT JOIN links lk ON lk.item_id = i.id AND lk.user_id = i.user_id
		WHERE i.user_id = ? AND i.lifecycle_state != 'removed'
		ORDER BY i.name COLLATE NOCASE, i.id`, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var items []BoardItem
	index := map[int64]int{}
	for rows.Next() {
		var it BoardItem
		if err := rows.Scan(&it.ID, &it.Name, &it.ModelNumber, &it.SerialNumber, &it.Status, &it.Quantity, &it.LocationID,
			&it.ImagePath, &it.Birthday, &it.LifecycleState, &it.ShortSlug); err != nil {
			return nil, err
		}
		if _, dup := index[it.ID]; dup {
			continue // an item with two link rows: keep the first
		}
		index[it.ID] = len(items)
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return items, nil
	}

	tagRows, err := d.Conn.Query(`
		SELECT it.item_id, t.id, t.name
		FROM item_tags it
		JOIN items i ON i.id = it.item_id AND i.user_id = ?
		JOIN tags t ON t.id = it.tag_id AND t.user_id = i.user_id
		WHERE i.lifecycle_state != 'removed' AND t.lifecycle_state != 'removed'
		ORDER BY t.name COLLATE NOCASE`, uid)
	if err != nil {
		return nil, err
	}
	defer tagRows.Close()
	for tagRows.Next() {
		var itemID, tagID int64
		var name string
		if err := tagRows.Scan(&itemID, &tagID, &name); err != nil {
			return nil, err
		}
		if i, ok := index[itemID]; ok {
			items[i].TagIDs = append(items[i].TagIDs, tagID)
			items[i].TagNames = append(items[i].TagNames, name)
		}
	}
	return items, tagRows.Err()
}
