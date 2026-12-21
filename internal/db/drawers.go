package db

import (
	"database/sql"
	"errors"
	"fmt"
)

const MaxGridSize = 20

// SetLocationGrid turns a location into a container array (or resizes/disables one).
// Shrinking is rejected while drawers occupy cells outside the new bounds.
func (d *DB) SetLocationGrid(uid, id int64, rows, cols int64) error {
	if !owns(d.Conn, "locations", uid, id) {
		return sql.ErrNoRows
	}
	if rows < 0 || cols < 0 || rows > MaxGridSize || cols > MaxGridSize {
		return fmt.Errorf("grid size must be between 0 and %d", MaxGridSize)
	}
	// A container array needs both dimensions; treat a half-set grid as disabled
	if rows == 0 || cols == 0 {
		rows, cols = 0, 0
	}

	var occupied int
	err := d.Conn.QueryRow(
		"SELECT COUNT(*) FROM locations WHERE parent_id = ? AND user_id = ? AND grid_row IS NOT NULL AND (grid_row >= ? OR grid_col >= ?)",
		id, uid, rows, cols,
	).Scan(&occupied)
	if err != nil {
		return err
	}
	if occupied > 0 {
		return fmt.Errorf("cannot shrink container array: %d drawer(s) sit outside the new size", occupied)
	}

	_, err = d.Conn.Exec("UPDATE locations SET grid_rows = ?, grid_cols = ?, updated_at = datetime('now') WHERE id = ? AND user_id = ?", rows, cols, id, uid)
	return err
}

// ListDrawers returns the active drawers of a container array with a content
// summary. Counts follow the app's one rule: every item that is not removed.
func (d *DB) ListDrawers(uid, arrayID int64) ([]Drawer, error) {
	rows, err := d.Conn.Query(`
		SELECT l.id, l.name, l.slug, l.color, l.grid_row, l.grid_col,
		       COUNT(i.id) AS item_count,
		       COALESCE(GROUP_CONCAT(i.name, ', '), '') AS item_names
		FROM locations l
		LEFT JOIN items i ON i.location_id = l.id AND i.user_id = l.user_id AND i.lifecycle_state != 'removed'
		WHERE l.parent_id = ? AND l.user_id = ? AND l.grid_row IS NOT NULL AND l.grid_col IS NOT NULL AND l.lifecycle_state = 'active'
		GROUP BY l.id
		ORDER BY l.grid_row, l.grid_col`,
		arrayID, uid,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var drawers []Drawer
	for rows.Next() {
		var dr Drawer
		if err := rows.Scan(&dr.ID, &dr.Name, &dr.Slug, &dr.Color, &dr.Row, &dr.Col, &dr.ItemCount, &dr.ItemNames); err != nil {
			return nil, err
		}
		drawers = append(drawers, dr)
	}
	return drawers, rows.Err()
}

// CreateDrawer creates a child location occupying a cell of a container array.
func (d *DB) CreateDrawer(uid, arrayID int64, row, col int64, name, color string) (*Location, error) {
	array, err := d.GetLocation(uid, arrayID)
	if err != nil {
		return nil, err
	}
	if array.GridRows == 0 || array.GridCols == 0 {
		return nil, ErrNotAnArray
	}
	if row < 0 || col < 0 || row >= array.GridRows || col >= array.GridCols {
		return nil, ErrOutOfBounds
	}

	tx, err := d.Conn.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var occupied int
	err = tx.QueryRow(
		"SELECT COUNT(*) FROM locations WHERE parent_id = ? AND user_id = ? AND grid_row = ? AND grid_col = ? AND lifecycle_state = 'active'",
		arrayID, uid, row, col,
	).Scan(&occupied)
	if err != nil {
		return nil, err
	}
	if occupied > 0 {
		return nil, ErrOccupied
	}

	uniqueSlug, err := uniqueLocationSlug(tx, name, 0)
	if err != nil {
		return nil, err
	}

	res, err := tx.Exec(
		"INSERT INTO locations (user_id, name, slug, description, parent_id, grid_row, grid_col, color) VALUES (?, ?, ?, '', ?, ?, ?, ?)",
		uid, name, uniqueSlug, arrayID, row, col, color,
	)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()

	if err := tx.Commit(); err != nil {
		return nil, err
	}

	return &Location{
		ID:       id,
		UserID:   uid,
		Name:     name,
		Slug:     uniqueSlug,
		ParentID: sql.NullInt64{Int64: arrayID, Valid: true},
		GridRow:  sql.NullInt64{Int64: row, Valid: true},
		GridCol:  sql.NullInt64{Int64: col, Valid: true},
		Color:    color,
	}, nil
}

// UpdateDrawer renames and recolors a drawer, optionally moving it to another
// parent location (which frees its slot in the container array).
func (d *DB) UpdateDrawer(uid, id int64, name, color string, parentID sql.NullInt64) error {
	tx, err := d.Conn.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var oldParentID sql.NullInt64
	if err := tx.QueryRow("SELECT parent_id FROM locations WHERE id = ? AND user_id = ?", id, uid).Scan(&oldParentID); err != nil {
		return err
	}
	if parentID.Valid && !owns(tx, "locations", uid, parentID.Int64) {
		return ErrNotYours
	}

	uniqueSlug, err := uniqueLocationSlug(tx, name, id)
	if err != nil {
		return err
	}

	_, err = tx.Exec(
		"UPDATE locations SET name = ?, slug = ?, color = ?, parent_id = ?, updated_at = datetime('now') WHERE id = ? AND user_id = ?",
		name, uniqueSlug, color, parentID, id, uid,
	)
	if err != nil {
		return err
	}

	// Reparenting pulls a drawer out of its container array grid, freeing the slot
	if oldParentID != parentID {
		if _, err = tx.Exec("UPDATE locations SET grid_row = NULL, grid_col = NULL WHERE id = ?", id); err != nil {
			return err
		}
	}

	return tx.Commit()
}

// DrawerSwap tells where MoveDrawer put things: the moved drawer's new cell,
// and the drawer that sat there before (SwappedID 0 when the cell was empty),
// now in the moved drawer's old cell.
type DrawerSwap struct {
	DrawerID, Row, Col          int64
	SwappedID, FromRow, FromCol int64
}

// MoveDrawer moves a drawer to a target cell of its container array. If the
// target cell is occupied, the two drawers swap positions.
func (d *DB) MoveDrawer(uid, drawerID, toRow, toCol int64) (*DrawerSwap, error) {
	drawer, err := d.GetLocation(uid, drawerID)
	if err != nil {
		return nil, err
	}
	if !drawer.ParentID.Valid || !drawer.GridRow.Valid || !drawer.GridCol.Valid {
		return nil, ErrNotADrawer
	}

	array, err := d.GetLocation(uid, drawer.ParentID.Int64)
	if err != nil {
		return nil, err
	}
	if toRow < 0 || toCol < 0 || toRow >= array.GridRows || toCol >= array.GridCols {
		return nil, ErrOutOfBounds
	}

	tx, err := d.Conn.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	swap := &DrawerSwap{DrawerID: drawerID, Row: toRow, Col: toCol, FromRow: drawer.GridRow.Int64, FromCol: drawer.GridCol.Int64}
	var occupant sql.NullInt64
	err = tx.QueryRow("SELECT id FROM locations WHERE parent_id = ? AND user_id = ? AND grid_row = ? AND grid_col = ? AND lifecycle_state = 'active' AND id != ? LIMIT 1",
		array.ID, uid, toRow, toCol, drawerID).Scan(&occupant)
	if err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	swap.SwappedID = occupant.Int64

	// Move any occupant of the target cell into the source cell (swap)
	_, err = tx.Exec(
		"UPDATE locations SET grid_row = ?, grid_col = ?, updated_at = datetime('now') WHERE parent_id = ? AND user_id = ? AND grid_row = ? AND grid_col = ? AND lifecycle_state = 'active' AND id != ?",
		drawer.GridRow.Int64, drawer.GridCol.Int64, array.ID, uid, toRow, toCol, drawerID,
	)
	if err != nil {
		return nil, err
	}

	_, err = tx.Exec(
		"UPDATE locations SET grid_row = ?, grid_col = ?, updated_at = datetime('now') WHERE id = ? AND user_id = ?",
		toRow, toCol, drawerID, uid,
	)
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return swap, nil
}

// Errors of the drawer grid that a person can act on.
var (
	ErrNotADrawer  = errors.New("location is not a drawer in a container array")
	ErrNotAnArray  = errors.New("location is not a container array")
	ErrOutOfBounds = errors.New("drawer position out of bounds")
	ErrOccupied    = errors.New("drawer slot is already occupied")
	ErrNotActive   = errors.New("location is archived or removed")
)

// DrawersOutside counts the drawers of a container array that would sit
// outside a grid of rows x cols (0 x 0 = no grid at all). A location form
// checks it before it saves anything, so a refused resize changes nothing.
func (d *DB) DrawersOutside(uid, id, rows, cols int64) (int, error) {
	var n int
	err := d.Conn.QueryRow(
		"SELECT COUNT(*) FROM locations WHERE parent_id = ? AND user_id = ? AND grid_row IS NOT NULL AND (grid_row >= ? OR grid_col >= ?)",
		id, uid, rows, cols,
	).Scan(&n)
	return n, err
}

// PlaceDrawer puts an existing sub-location of a container array into a free
// cell of that array: the way back for a drawer that lost its cell (archived
// or removed, then restored) and for a sub-location that should become one.
// The location must be the user's, active, a direct child of an array; the
// cell must be inside the grid and free. A location that already has a cell
// is moved to the new one.
func (d *DB) PlaceDrawer(uid, locID, row, col int64) (*Location, error) {
	loc, err := d.GetLocation(uid, locID)
	if err != nil {
		return nil, err
	}
	if !loc.ParentID.Valid {
		return nil, ErrNotAnArray
	}
	if loc.LifecycleState != "active" {
		return nil, ErrNotActive
	}
	array, err := d.GetLocation(uid, loc.ParentID.Int64)
	if err != nil {
		return nil, err
	}
	if array.GridRows == 0 || array.GridCols == 0 {
		return nil, ErrNotAnArray
	}
	if row < 0 || col < 0 || row >= array.GridRows || col >= array.GridCols {
		return nil, ErrOutOfBounds
	}

	tx, err := d.Conn.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var occupied int
	if err := tx.QueryRow(
		"SELECT COUNT(*) FROM locations WHERE parent_id = ? AND user_id = ? AND grid_row = ? AND grid_col = ? AND lifecycle_state = 'active' AND id != ?",
		array.ID, uid, row, col, locID,
	).Scan(&occupied); err != nil {
		return nil, err
	}
	if occupied > 0 {
		return nil, ErrOccupied
	}
	if _, err := tx.Exec("UPDATE locations SET grid_row = ?, grid_col = ?, updated_at = datetime('now') WHERE id = ? AND user_id = ?", row, col, locID, uid); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	loc.GridRow = sql.NullInt64{Int64: row, Valid: true}
	loc.GridCol = sql.NullInt64{Int64: col, Valid: true}
	return loc, nil
}
