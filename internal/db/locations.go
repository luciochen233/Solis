package db

import (
	"database/sql"
	"fmt"
	"time"

)

type Location struct {
	ID             int64
	UserID         int64
	Name           string
	Slug           string
	Description    string
	ParentID       sql.NullInt64
	ParentName     sql.NullString // Resolved parent location name
	ImagePath      string
	LifecycleState string // 'active', 'archived', 'removed'
	GridRows       int64  // Container array height (0 = not a container array)
	GridCols       int64  // Container array width (0 = not a container array)
	GridRow        sql.NullInt64
	GridCol        sql.NullInt64
	Color          string
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// Drawer is a child location positioned inside a parent container array,
// enriched with a summary of its contents.
type Drawer struct {
	ID        int64
	Name      string
	Slug      string
	Color     string
	Row       int64
	Col       int64
	ItemCount int64
	ItemNames string // comma-separated preview of item names
}

func (d *DB) CreateLocation(uid int64, name, description string, parentID sql.NullInt64, imagePath string) (*Location, error) {
	tx, err := d.Conn.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	if parentID.Valid && !owns(tx, "locations", uid, parentID.Int64) {
		return nil, ErrNotYours
	}

	// Location slugs are public URLs shared by all users: a name another
	// user already has ("Garage") simply gets the next free suffix.
	uniqueSlug, err := uniqueLocationSlug(tx, name, 0)
	if err != nil {
		return nil, err
	}

	res, err := tx.Exec(
		"INSERT INTO locations (user_id, name, slug, description, parent_id, image_path) VALUES (?, ?, ?, ?, ?, ?)",
		uid, name, uniqueSlug, description, parentID, imagePath,
	)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()

	if err := tx.Commit(); err != nil {
		return nil, err
	}

	return &Location{
		ID:          id,
		UserID:      uid,
		Name:        name,
		Slug:        uniqueSlug,
		Description: description,
		ParentID:    parentID,
		ImagePath:   imagePath,
		CreatedAt:   time.Now(),
		UpdatedAt:   time.Now(),
	}, nil
}

func (d *DB) GetLocation(uid, id int64) (*Location, error) {
	row := d.Conn.QueryRow(`
		SELECT l.id, l.name, l.slug, l.description, l.parent_id, p.name AS parent_name, l.image_path, l.lifecycle_state, l.grid_rows, l.grid_cols, l.grid_row, l.grid_col, l.color, l.created_at, l.updated_at, l.user_id
		FROM locations l 
		LEFT JOIN locations p ON l.parent_id = p.id AND p.user_id = l.user_id
		WHERE l.id = ? AND l.user_id = ?`,
		id, uid,
	)
	return scanLocation(row)
}

// PublicLocationBySlug finds a location by its slug, whoever owns it: slugs
// are public URLs. Only the public pages use it; they read Location.UserID
// and go on with that user's scoped methods.
func (d *DB) PublicLocationBySlug(slug string) (*Location, error) {
	row := d.Conn.QueryRow(`
		SELECT l.id, l.name, l.slug, l.description, l.parent_id, p.name AS parent_name, l.image_path, l.lifecycle_state, l.grid_rows, l.grid_cols, l.grid_row, l.grid_col, l.color, l.created_at, l.updated_at, l.user_id
		FROM locations l 
		LEFT JOIN locations p ON l.parent_id = p.id AND p.user_id = l.user_id
		WHERE l.slug = ?`,
		slug,
	)
	return scanLocation(row)
}

func (d *DB) UpdateLocation(uid, id int64, name, description string, parentID sql.NullInt64, imagePath string) error {
	if !owns(d.Conn, "locations", uid, id) {
		return sql.ErrNoRows
	}
	if id == d.defaultLocationID(uid) && name != "Default Room" {
		return fmt.Errorf("cannot rename the Default Room")
	}

	tx, err := d.Conn.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var oldName string
	var oldParentID sql.NullInt64
	err = tx.QueryRow("SELECT name, parent_id FROM locations WHERE id = ? AND user_id = ?", id, uid).Scan(&oldName, &oldParentID)
	if err != nil {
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
		"UPDATE locations SET name = ?, slug = ?, description = ?, parent_id = ?, image_path = ?, updated_at = datetime('now') WHERE id = ? AND user_id = ?",
		name, uniqueSlug, description, parentID, imagePath, id, uid,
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

func (d *DB) DeleteLocation(uid, id int64) error {
	if !owns(d.Conn, "locations", uid, id) {
		return sql.ErrNoRows
	}
	defaultRoom := d.defaultLocationID(uid)
	if id == defaultRoom {
		return fmt.Errorf("cannot delete the Default Room")
	}

	tx, err := d.Conn.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// Move items in this location to the user's Default Room
	_, err = tx.Exec("UPDATE items SET location_id = ? WHERE location_id = ? AND user_id = ?", defaultRoom, id, uid)
	if err != nil {
		return err
	}

	// Set parent references to NULL
	_, err = tx.Exec("UPDATE locations SET parent_id = NULL WHERE parent_id = ? AND user_id = ?", id, uid)
	if err != nil {
		return err
	}

	// Delete the location
	_, err = tx.Exec("DELETE FROM locations WHERE id = ? AND user_id = ?", id, uid)
	if err != nil {
		return err
	}

	return tx.Commit()
}

func (d *DB) SoftRemoveLocation(uid, id int64) error {
	if !owns(d.Conn, "locations", uid, id) {
		return sql.ErrNoRows
	}
	if id == d.defaultLocationID(uid) {
		return fmt.Errorf("cannot remove the Default Room")
	}
	// Clearing the grid position leaves an empty drawer slot behind in the parent container array
	_, err := d.Conn.Exec("UPDATE locations SET lifecycle_state = 'removed', grid_row = NULL, grid_col = NULL, updated_at = datetime('now') WHERE id = ? AND user_id = ?", id, uid)
	return err
}

func (d *DB) ArchiveLocation(uid, id int64) error {
	if !owns(d.Conn, "locations", uid, id) {
		return sql.ErrNoRows
	}
	if id == d.defaultLocationID(uid) {
		return fmt.Errorf("cannot archive the Default Room")
	}
	_, err := d.Conn.Exec("UPDATE locations SET lifecycle_state = 'archived', grid_row = NULL, grid_col = NULL, updated_at = datetime('now') WHERE id = ? AND user_id = ?", id, uid)
	return err
}

func (d *DB) RestoreLocation(uid, id int64) error {
	res, err := d.Conn.Exec("UPDATE locations SET lifecycle_state = 'active', updated_at = datetime('now') WHERE id = ? AND user_id = ?", id, uid)
	if err != nil {
		return err
	}
	return oneRow(res)
}

func (d *DB) ListLocations(uid int64, showRemoved bool) ([]Location, error) {
	query := `
		SELECT l.id, l.name, l.slug, l.description, l.parent_id, p.name AS parent_name, l.image_path, l.lifecycle_state, l.grid_rows, l.grid_cols, l.grid_row, l.grid_col, l.color, l.created_at, l.updated_at, l.user_id
		FROM locations l 
		LEFT JOIN locations p ON l.parent_id = p.id AND p.user_id = l.user_id
		WHERE l.user_id = ?`
	if !showRemoved {
		query += " AND l.lifecycle_state != 'removed'"
	}
	query += " ORDER BY CASE l.lifecycle_state WHEN 'archived' THEN 1 WHEN 'removed' THEN 2 ELSE 0 END, l.name ASC"

	rows, err := d.Conn.Query(query, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var locations []Location
	for rows.Next() {
		var l Location
		var parentID sql.NullInt64
		var parentName sql.NullString
		var created, updated string
		if err := rows.Scan(&l.ID, &l.Name, &l.Slug, &l.Description, &parentID, &parentName, &l.ImagePath, &l.LifecycleState, &l.GridRows, &l.GridCols, &l.GridRow, &l.GridCol, &l.Color, &created, &updated, &l.UserID); err != nil {
			return nil, err
		}
		l.ParentID = parentID
		l.ParentName = parentName
		l.CreatedAt, _ = time.Parse("2006-01-02 15:04:05", created)
		l.UpdatedAt, _ = time.Parse("2006-01-02 15:04:05", updated)
		locations = append(locations, l)
	}
	return locations, rows.Err()
}

func (d *DB) ListChildLocations(uid, parentID int64, showRemoved bool) ([]Location, error) {
	query := `
		SELECT l.id, l.name, l.slug, l.description, l.parent_id, p.name AS parent_name, l.image_path, l.lifecycle_state, l.grid_rows, l.grid_cols, l.grid_row, l.grid_col, l.color, l.created_at, l.updated_at, l.user_id
		FROM locations l 
		LEFT JOIN locations p ON l.parent_id = p.id AND p.user_id = l.user_id
		WHERE l.parent_id = ? AND l.user_id = ?`
	if !showRemoved {
		query += " AND l.lifecycle_state != 'removed'"
	}
	query += " ORDER BY CASE l.lifecycle_state WHEN 'archived' THEN 1 WHEN 'removed' THEN 2 ELSE 0 END, l.name ASC"

	rows, err := d.Conn.Query(query, parentID, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var locations []Location
	for rows.Next() {
		var l Location
		var pID sql.NullInt64
		var pName sql.NullString
		var created, updated string
		if err := rows.Scan(&l.ID, &l.Name, &l.Slug, &l.Description, &pID, &pName, &l.ImagePath, &l.LifecycleState, &l.GridRows, &l.GridCols, &l.GridRow, &l.GridCol, &l.Color, &created, &updated, &l.UserID); err != nil {
			return nil, err
		}
		l.ParentID = pID
		l.ParentName = pName
		l.CreatedAt, _ = time.Parse("2006-01-02 15:04:05", created)
		l.UpdatedAt, _ = time.Parse("2006-01-02 15:04:05", updated)
		locations = append(locations, l)
	}
	return locations, nil
}

func scanLocation(row interface {
	Scan(dest ...any) error
}) (*Location, error) {
	var l Location
	var parentID sql.NullInt64
	var parentName sql.NullString
	var created, updated string
	if err := row.Scan(&l.ID, &l.Name, &l.Slug, &l.Description, &parentID, &parentName, &l.ImagePath, &l.LifecycleState, &l.GridRows, &l.GridCols, &l.GridRow, &l.GridCol, &l.Color, &created, &updated, &l.UserID); err != nil {
		return nil, err
	}
	l.ParentID = parentID
	l.ParentName = parentName
	l.CreatedAt, _ = time.Parse("2006-01-02 15:04:05", created)
	l.UpdatedAt, _ = time.Parse("2006-01-02 15:04:05", updated)
	return &l, nil
}

func (d *DB) MoveLocationParent(uid, locID, newParentID int64) error {
	var pID sql.NullInt64
	if newParentID > 0 {
		if !owns(d.Conn, "locations", uid, newParentID) {
			return ErrNotYours
		}
		pID = sql.NullInt64{Int64: newParentID, Valid: true}
	}
	// Reparenting pulls a drawer out of its container array grid, freeing the slot
	res, err := d.Conn.Exec("UPDATE locations SET parent_id = ?, grid_row = NULL, grid_col = NULL, updated_at = datetime('now') WHERE id = ? AND user_id = ?", pID, locID, uid)
	if err != nil {
		return err
	}
	return oneRow(res)
}

