package db

import (
	"fmt"
	"strings"
	"time"
)

type Tag struct {
	ID             int64
	UserID         int64
	Name           string
	Color          string // Hex representation, e.g. "#3b82f6"
	Description    string
	LifecycleState string // 'active', 'archived', 'removed'
	CreatedAt      time.Time
}

const tagColumns = "id, name, color, description, lifecycle_state, created_at, user_id"

func (d *DB) CreateTag(uid int64, name, color, description string) (*Tag, error) {
	if color == "" {
		color = "#e2e8f0" // default soft light gray
	}
	res, err := d.Conn.Exec(
		"INSERT INTO tags (user_id, name, color, description) VALUES (?, ?, ?, ?)",
		uid, name, color, description,
	)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return &Tag{
		ID:          id,
		UserID:      uid,
		Name:        name,
		Color:       color,
		Description: description,
		CreatedAt:   time.Now(),
	}, nil
}

func (d *DB) GetTag(uid, id int64) (*Tag, error) {
	row := d.Conn.QueryRow("SELECT "+tagColumns+" FROM tags WHERE id = ? AND user_id = ?", id, uid)
	return scanTag(row)
}

func (d *DB) GetTagByName(uid int64, name string) (*Tag, error) {
	row := d.Conn.QueryRow("SELECT "+tagColumns+" FROM tags WHERE name = ? AND user_id = ?", name, uid)
	return scanTag(row)
}

// TagNameTaken reports the name of another of the user's tags that differs
// from name only in letter case (or not at all), so "fragile" is refused
// next to "Fragile". exceptID is the tag being renamed (0 when creating).
func (d *DB) TagNameTaken(uid int64, name string, exceptID int64) (string, bool) {
	var other string
	err := d.Conn.QueryRow("SELECT name FROM tags WHERE user_id = ? AND id != ? AND name = ? COLLATE NOCASE LIMIT 1", uid, exceptID, name).Scan(&other)
	return other, err == nil
}

// tagName returns the name of the user's tag, or sql.ErrNoRows.
func (d *DB) tagName(uid, id int64) (string, error) {
	var name string
	err := d.Conn.QueryRow("SELECT name FROM tags WHERE id = ? AND user_id = ?", id, uid).Scan(&name)
	return name, err
}

func (d *DB) UpdateTag(uid, id int64, name, color, description string) error {
	if color == "" {
		color = "#e2e8f0"
	}

	oldName, err := d.tagName(uid, id)
	if err != nil {
		return err
	}
	if oldName == "Default Room" && name != "Default Room" {
		return fmt.Errorf("cannot rename the Default Room tag")
	}

	_, err = d.Conn.Exec(
		"UPDATE tags SET name = ?, color = ?, description = ? WHERE id = ? AND user_id = ?",
		name, color, description, id, uid,
	)
	return err
}

func (d *DB) DeleteTag(uid, id int64) error {
	name, err := d.tagName(uid, id)
	if err != nil {
		return err
	}
	if name == "Default Room" {
		return fmt.Errorf("cannot delete the Default Room tag")
	}

	tx, err := d.Conn.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Foreign keys may be off on this connection, so item_tags is cleared
	// here rather than left to ON DELETE CASCADE.
	if _, err := tx.Exec("DELETE FROM item_tags WHERE tag_id = ?", id); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM tags WHERE id = ? AND user_id = ?", id, uid); err != nil {
		return err
	}
	return tx.Commit()
}

func (d *DB) setTagState(uid, id int64, state, verb string) error {
	name, err := d.tagName(uid, id)
	if err != nil {
		return err
	}
	if verb != "" && name == "Default Room" {
		return fmt.Errorf("cannot %s the Default Room tag", verb)
	}
	_, err = d.Conn.Exec("UPDATE tags SET lifecycle_state = ? WHERE id = ? AND user_id = ?", state, id, uid)
	return err
}

func (d *DB) SoftRemoveTag(uid, id int64) error { return d.setTagState(uid, id, "removed", "remove") }

func (d *DB) ArchiveTag(uid, id int64) error { return d.setTagState(uid, id, "archived", "archive") }

func (d *DB) RestoreTag(uid, id int64) error { return d.setTagState(uid, id, "active", "") }

func (d *DB) ListTags(uid int64, showRemoved bool) ([]Tag, error) {
	query := "SELECT " + tagColumns + " FROM tags WHERE user_id = ?"
	if !showRemoved {
		query += " AND lifecycle_state != 'removed'"
	}
	query += " ORDER BY CASE lifecycle_state WHEN 'archived' THEN 1 WHEN 'removed' THEN 2 ELSE 0 END, name COLLATE NOCASE ASC"

	rows, err := d.Conn.Query(query, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var tags []Tag
	for rows.Next() {
		t, err := scanTag(rows)
		if err != nil {
			return nil, err
		}
		tags = append(tags, *t)
	}
	return tags, rows.Err()
}

func scanTag(row interface {
	Scan(dest ...any) error
}) (*Tag, error) {
	var t Tag
	var created string
	if err := row.Scan(&t.ID, &t.Name, &t.Color, &t.Description, &t.LifecycleState, &created, &t.UserID); err != nil {
		return nil, err
	}
	t.CreatedAt, _ = time.Parse("2006-01-02 15:04:05", created)
	return &t, nil
}

// ItemCountsByTag counts the user's items (not removed) that carry each tag.
func (d *DB) ItemCountsByTag(uid int64) (map[int64]int, error) {
	rows, err := d.Conn.Query(`SELECT it.tag_id, COUNT(*) FROM item_tags it
		JOIN items i ON i.id = it.item_id AND i.user_id = ? AND i.lifecycle_state != 'removed'
		JOIN tags t ON t.id = it.tag_id AND t.user_id = i.user_id
		GROUP BY it.tag_id`, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int{}
	for rows.Next() {
		var id int64
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

// IsDuplicateTag reports whether err is the database refusing a second tag
// of the same name for one user.
func IsDuplicateTag(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}
