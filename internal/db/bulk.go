package db

import (
	"database/sql"
	"strings"
)

// ItemMove asks for one item to go to one location.
type ItemMove struct {
	ID         int64 `json:"id"`
	LocationID int64 `json:"location_id"`
}

// ItemMoved is a move that was made: From is the location the item was in
// (NULL when it had none), To where it is now.
type ItemMoved struct {
	ID   int64
	From sql.NullInt64
	To   int64
}

// StatusChange asks for one item to get a status.
type StatusChange struct {
	ID     int64  `json:"id"`
	Status string `json:"status"`
}

// StatusChanged is a status change that was made, with the old status.
type StatusChanged struct {
	ID   int64
	From string
	To   string
}

// placeholders returns "?, ?, ?" for n values.
func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?, ", n), ", ")
}

func int64Args(ids []int64) []any {
	out := make([]any, len(ids))
	for i, id := range ids {
		out[i] = id
	}
	return out
}

func distinct(ids []int64) []int64 {
	seen := make(map[int64]bool, len(ids))
	var out []int64
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// MoveItems moves several of the user's items at once, all or nothing.
// Every item must be the user's and not removed, and every target one of the
// user's active locations; otherwise nothing changes and the answer is
// sql.ErrNoRows (a foreign row looks exactly like a missing one). An item
// asked for twice goes where its last move says. The result is in the order
// of the request, one entry per item.
func (d *DB) MoveItems(uid int64, moves []ItemMove) ([]ItemMoved, error) {
	if len(moves) == 0 {
		return nil, nil
	}
	target := map[int64]int64{}
	var order []int64
	var places []int64
	for _, m := range moves {
		if _, ok := target[m.ID]; !ok {
			order = append(order, m.ID)
		}
		target[m.ID] = m.LocationID
		places = append(places, m.LocationID)
	}
	places = distinct(places)

	tx, err := d.Conn.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	from := map[int64]sql.NullInt64{}
	rows, err := tx.Query("SELECT id, location_id FROM items WHERE user_id = ? AND lifecycle_state != 'removed' AND id IN ("+placeholders(len(order))+")",
		append([]any{uid}, int64Args(order)...)...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id int64
		var loc sql.NullInt64
		if err := rows.Scan(&id, &loc); err != nil {
			rows.Close()
			return nil, err
		}
		from[id] = loc
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(from) != len(order) {
		return nil, sql.ErrNoRows
	}

	var n int
	if err := tx.QueryRow("SELECT COUNT(*) FROM locations WHERE user_id = ? AND lifecycle_state = 'active' AND id IN ("+placeholders(len(places))+")",
		append([]any{uid}, int64Args(places)...)...).Scan(&n); err != nil {
		return nil, err
	}
	if n != len(places) {
		return nil, sql.ErrNoRows
	}

	stmt, err := tx.Prepare("UPDATE items SET location_id = ?, updated_at = datetime('now') WHERE id = ? AND user_id = ?")
	if err != nil {
		return nil, err
	}
	defer stmt.Close()
	out := make([]ItemMoved, 0, len(order))
	for _, id := range order {
		res, err := stmt.Exec(target[id], id, uid)
		if err != nil {
			return nil, err
		}
		if err := oneRow(res); err != nil {
			return nil, err
		}
		out = append(out, ItemMoved{ID: id, From: from[id], To: target[id]})
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

// SetItemStatuses gives several of the user's items a status at once, all or
// nothing, and returns each item's old status. Statuses are not checked here:
// the caller validates them. Missing, removed or foreign items make the whole
// call fail with sql.ErrNoRows and change nothing.
func (d *DB) SetItemStatuses(uid int64, changes []StatusChange) ([]StatusChanged, error) {
	if len(changes) == 0 {
		return nil, nil
	}
	want := map[int64]string{}
	var order []int64
	for _, c := range changes {
		if _, ok := want[c.ID]; !ok {
			order = append(order, c.ID)
		}
		want[c.ID] = c.Status
	}

	tx, err := d.Conn.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	old := map[int64]string{}
	rows, err := tx.Query("SELECT id, status FROM items WHERE user_id = ? AND lifecycle_state != 'removed' AND id IN ("+placeholders(len(order))+")",
		append([]any{uid}, int64Args(order)...)...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id int64
		var status string
		if err := rows.Scan(&id, &status); err != nil {
			rows.Close()
			return nil, err
		}
		old[id] = status
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(old) != len(order) {
		return nil, sql.ErrNoRows
	}

	stmt, err := tx.Prepare("UPDATE items SET status = ?, updated_at = datetime('now') WHERE id = ? AND user_id = ?")
	if err != nil {
		return nil, err
	}
	defer stmt.Close()
	out := make([]StatusChanged, 0, len(order))
	for _, id := range order {
		res, err := stmt.Exec(want[id], id, uid)
		if err != nil {
			return nil, err
		}
		if err := oneRow(res); err != nil {
			return nil, err
		}
		out = append(out, StatusChanged{ID: id, From: old[id], To: want[id]})
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

// CountItemsByLocation counts the user's items (not removed) directly in
// each location.
func (d *DB) CountItemsByLocation(uid int64) (map[int64]int, error) {
	rows, err := d.Conn.Query(`SELECT location_id, COUNT(*) FROM items
		WHERE user_id = ? AND lifecycle_state != 'removed' AND location_id IS NOT NULL GROUP BY location_id`, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int{}
	for rows.Next() {
		var loc int64
		var n int
		if err := rows.Scan(&loc, &n); err != nil {
			return nil, err
		}
		out[loc] = n
	}
	return out, rows.Err()
}

// ItemLinkSlugs returns the short-link slug of each of the given items of the
// user that has one.
func (d *DB) ItemLinkSlugs(uid int64, itemIDs []int64) (map[int64]string, error) {
	out := map[int64]string{}
	if len(itemIDs) == 0 {
		return out, nil
	}
	ids := distinct(itemIDs)
	rows, err := d.Conn.Query("SELECT item_id, slug FROM links WHERE user_id = ? AND item_id IN ("+placeholders(len(ids))+")",
		append([]any{uid}, int64Args(ids)...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var slug string
		if err := rows.Scan(&id, &slug); err != nil {
			return nil, err
		}
		out[id] = slug
	}
	return out, rows.Err()
}
