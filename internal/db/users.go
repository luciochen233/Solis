package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"Solis/internal/slug"
)

// OwnerID is the user who owns everything that existed before Solis had
// users: the first [[users]] entry, or the single implicit user of a config
// without any.
const OwnerID int64 = 1

// User is one person with an inventory of their own. Every location, tag,
// item, link and found report belongs to exactly one user, and every method
// of DB that reads or writes them takes the user's id and touches nothing
// of anyone else's.
type User struct {
	ID            int64
	Email         string // "" only for the implicit owner of a config without [[users]]
	Name          string
	FoundContact  string // "" means the global [found] contact
	FoundNotifyTo string // "" means the global [found] notify_to
	// DefaultLocationID is this user's "Default Room": where items without a
	// location go, and the one location that cannot be renamed or deleted.
	DefaultLocationID int64
	CreatedAt         time.Time
}

// IsOwner reports whether u is the owner (user 1).
func (u *User) IsOwner() bool { return u != nil && u.ID == OwnerID }

// DisplayName is the name to show for u: the name, else the email.
func (u *User) DisplayName() string {
	if u == nil {
		return ""
	}
	if u.Name != "" {
		return u.Name
	}
	return u.Email
}

// UserSpec is one [[users]] entry of the config, as SyncUsers needs it.
type UserSpec struct {
	Email         string
	Name          string
	FoundContact  string
	FoundNotifyTo string
}

const userColumns = "id, email, name, found_contact, found_notify_to, COALESCE(default_location_id, 0), created_at"

func scanUser(row interface{ Scan(...any) error }) (*User, error) {
	var u User
	var created string
	if err := row.Scan(&u.ID, &u.Email, &u.Name, &u.FoundContact, &u.FoundNotifyTo, &u.DefaultLocationID, &created); err != nil {
		return nil, err
	}
	u.CreatedAt, _ = time.Parse("2006-01-02 15:04:05", created)
	return &u, nil
}

// GetUser returns the user with the given id, or sql.ErrNoRows.
func (d *DB) GetUser(id int64) (*User, error) {
	return scanUser(d.Conn.QueryRow("SELECT "+userColumns+" FROM users WHERE id = ?", id))
}

// GetUserByEmail returns the user with the given email (case does not
// matter), or sql.ErrNoRows. An empty email never matches.
func (d *DB) GetUserByEmail(email string) (*User, error) {
	email = strings.TrimSpace(email)
	if email == "" {
		return nil, sql.ErrNoRows
	}
	return scanUser(d.Conn.QueryRow("SELECT "+userColumns+" FROM users WHERE email = ? COLLATE NOCASE AND email != ''", email))
}

// ListUsers returns every user, owner first.
func (d *DB) ListUsers() ([]User, error) {
	rows, err := d.Conn.Query("SELECT " + userColumns + " FROM users ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var users []User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		users = append(users, *u)
	}
	return users, rows.Err()
}

// defaultLocationID returns the user's Default Room, or 0 if the user is
// unknown.
func (d *DB) defaultLocationID(uid int64) int64 {
	var id sql.NullInt64
	_ = d.Conn.QueryRow("SELECT default_location_id FROM users WHERE id = ?", uid).Scan(&id)
	return id.Int64
}

// SyncUsers brings the users table in line with the config's [[users]]:
// missing users are added (each with a Default Room of their own), names and
// found-item contacts are updated. Nothing is ever deleted: a user who is no
// longer in the config keeps their row and their data, and can no longer
// sign in.
//
// The first entry is the owner and must be user 1. The implicit owner of a
// config without [[users]] (email "") takes the first entry's email. Should
// user 1 already have another email, SyncUsers refuses rather than hand the
// owner's data to someone else: reordering [[users]] must never do that.
func (d *DB) SyncUsers(specs []UserSpec) error {
	if len(specs) == 0 {
		return nil
	}
	tx, err := d.Conn.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for i, spec := range specs {
		email := strings.TrimSpace(spec.Email)
		var id int64
		err := tx.QueryRow("SELECT id FROM users WHERE email = ? COLLATE NOCASE AND email != ''", email).Scan(&id)
		switch {
		case err == nil:
			if i == 0 && id != OwnerID {
				return fmt.Errorf("users: the first [[users]] entry (%s) is the owner, but that email belongs to user %d; the owner's entry must stay first", email, id)
			}
			if i > 0 && id == OwnerID {
				return fmt.Errorf("users: %s is the owner (user 1) and must be the first [[users]] entry", email)
			}
		case errors.Is(err, sql.ErrNoRows):
			if i == 0 {
				var ownerEmail string
				if err := tx.QueryRow("SELECT email FROM users WHERE id = ?", OwnerID).Scan(&ownerEmail); err != nil {
					return fmt.Errorf("users: reading the owner: %w", err)
				}
				if ownerEmail != "" {
					return fmt.Errorf("users: the first [[users]] entry (%s) is the owner, but user 1 is %s; change the entry back, or change user 1's email in the database on purpose", email, ownerEmail)
				}
				id = OwnerID
			} else {
				res, err := tx.Exec("INSERT INTO users (email) VALUES (?)", email)
				if err != nil {
					return fmt.Errorf("users: adding %s: %w", email, err)
				}
				id, _ = res.LastInsertId()
			}
		default:
			return fmt.Errorf("users: looking up %s: %w", email, err)
		}
		if _, err := tx.Exec("UPDATE users SET email = ?, name = ?, found_contact = ?, found_notify_to = ? WHERE id = ?",
			email, strings.TrimSpace(spec.Name), strings.TrimSpace(spec.FoundContact), strings.TrimSpace(spec.FoundNotifyTo), id); err != nil {
			return fmt.Errorf("users: updating %s: %w", email, err)
		}
		if err := ensureUserDefaults(tx, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// execer is what the migration helpers need from *sql.DB, *sql.Tx and *sql.Conn.
type execer interface {
	Exec(query string, args ...any) (sql.Result, error)
	QueryRow(query string, args ...any) *sql.Row
}

// ensureUserDefaults gives a user a Default Room (and its tag) unless they
// already have one. For the owner of a database from before users, the
// existing Default Room (location 1) is adopted.
func ensureUserDefaults(x execer, uid int64) error {
	var current sql.NullInt64
	if err := x.QueryRow("SELECT default_location_id FROM users WHERE id = ?", uid).Scan(&current); err != nil {
		return fmt.Errorf("users: reading user %d: %w", uid, err)
	}
	if current.Valid {
		var n int
		if err := x.QueryRow("SELECT COUNT(*) FROM locations WHERE id = ? AND user_id = ?", current.Int64, uid).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return nil
		}
	}
	if uid == OwnerID {
		var n int
		if err := x.QueryRow("SELECT COUNT(*) FROM locations WHERE id = 1 AND user_id = ?", OwnerID).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			_, err := x.Exec("UPDATE users SET default_location_id = 1 WHERE id = ?", OwnerID)
			return err
		}
	}

	locSlug, err := uniqueLocationSlug(x, "Default Room", 0)
	if err != nil {
		return err
	}
	res, err := x.Exec("INSERT INTO locations (user_id, name, slug, description) VALUES (?, 'Default Room', ?, 'Default Room for unassigned items')", uid, locSlug)
	if err != nil {
		return fmt.Errorf("users: creating the Default Room of user %d: %w", uid, err)
	}
	locID, _ := res.LastInsertId()
	if _, err := x.Exec("UPDATE users SET default_location_id = ? WHERE id = ?", locID, uid); err != nil {
		return err
	}
	var tags int
	if err := x.QueryRow("SELECT COUNT(*) FROM tags WHERE user_id = ? AND name = 'Default Room'", uid).Scan(&tags); err != nil {
		return err
	}
	if tags == 0 {
		if _, err := x.Exec("INSERT INTO tags (user_id, name, color, description) VALUES (?, 'Default Room', '#f59e0b', 'Default tag for items in Default Room')", uid); err != nil {
			return fmt.Errorf("users: creating the Default Room tag of user %d: %w", uid, err)
		}
	}
	return nil
}

// uniqueLocationSlug returns a slug for name that no location of any user
// has yet (location slugs are public URLs, one namespace for everyone),
// ignoring location exceptID. A taken slug gets a "-1", "-2", … suffix.
func uniqueLocationSlug(x execer, name string, exceptID int64) (string, error) {
	base := slug.Slugify(name)
	candidate := base
	for index := 1; ; index++ {
		var count int
		if err := x.QueryRow("SELECT COUNT(*) FROM locations WHERE slug = ? AND id != ?", candidate, exceptID).Scan(&count); err != nil {
			return "", err
		}
		if count == 0 {
			return candidate, nil
		}
		candidate = fmt.Sprintf("%s-%d", base, index)
	}
}

// ownedTables are the tables whose rows belong to a user directly.
var ownedTables = []string{"locations", "tags", "items", "links", "found_reports"}

// migrateUsers turns a single-user database into a multi-user one. Every
// step checks whether it has been done, so it runs on every start.
func migrateUsers(conn *sql.DB) error {
	for _, table := range ownedTables {
		if err := ensureColumn(conn, table, "user_id", "INTEGER NOT NULL DEFAULT 1"); err != nil {
			return err
		}
	}
	if err := rebuildTagsPerUser(conn); err != nil {
		return err
	}
	for _, stmt := range []string{
		"CREATE UNIQUE INDEX IF NOT EXISTS idx_tags_user_name ON tags(user_id, name)",
		"CREATE INDEX IF NOT EXISTS idx_locations_user ON locations(user_id)",
		"CREATE INDEX IF NOT EXISTS idx_items_user ON items(user_id)",
		"CREATE INDEX IF NOT EXISTS idx_links_user ON links(user_id)",
		"CREATE INDEX IF NOT EXISTS idx_found_reports_user ON found_reports(user_id)",
	} {
		if _, err := conn.Exec(stmt); err != nil {
			return fmt.Errorf("creating user index: %w", err)
		}
	}

	// The owner always exists: a config without [[users]] works exactly as
	// before, with everything belonging to user 1.
	if _, err := conn.Exec("INSERT OR IGNORE INTO users (id, email, name) VALUES (?, '', '')", OwnerID); err != nil {
		return fmt.Errorf("creating the owner: %w", err)
	}
	users, err := (&DB{Conn: conn}).ListUsers()
	if err != nil {
		return fmt.Errorf("listing users: %w", err)
	}
	for _, u := range users {
		if err := ensureUserDefaults(conn, u.ID); err != nil {
			return err
		}
	}
	return nil
}

// tagsNeedRebuild reports whether tags still carries the single-user
// "name UNIQUE" constraint, which would stop two users from both having a
// tag called "Tools".
func tagsNeedRebuild(x interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}) (bool, error) {
	ctx := context.Background()
	rows, err := x.QueryContext(ctx, "PRAGMA index_list(tags)")
	if err != nil {
		return false, err
	}
	var uniqueConstraints []string
	for rows.Next() {
		var seq, unique, partial int
		var name, origin string
		if err := rows.Scan(&seq, &name, &unique, &origin, &partial); err != nil {
			rows.Close()
			return false, err
		}
		if unique == 1 && origin == "u" {
			uniqueConstraints = append(uniqueConstraints, name)
		}
	}
	rows.Close()
	for _, index := range uniqueConstraints {
		cols, err := x.QueryContext(ctx, fmt.Sprintf("PRAGMA index_info(%q)", index))
		if err != nil {
			return false, err
		}
		var names []string
		for cols.Next() {
			var seqno, cid int
			var name sql.NullString
			if err := cols.Scan(&seqno, &cid, &name); err != nil {
				cols.Close()
				return false, err
			}
			names = append(names, name.String)
		}
		cols.Close()
		if len(names) == 1 && names[0] == "name" {
			return true, nil
		}
	}
	return false, nil
}

// rebuildTagsPerUser replaces the tags table by one without the global
// "name UNIQUE" (SQLite cannot drop a constraint in place), following
// SQLite's documented procedure: foreign keys off, new table, copy, drop,
// rename, check, all in one transaction. Ids are kept, so item_tags stays
// valid; the AUTOINCREMENT counter is kept too.
func rebuildTagsPerUser(db *sql.DB) error {
	ctx := context.Background()
	need, err := tagsNeedRebuild(db)
	if err != nil {
		return fmt.Errorf("checking the tags table: %w", err)
	}
	if !need {
		return nil
	}

	// PRAGMA foreign_keys only takes effect outside a transaction and per
	// connection, so the whole rebuild runs on one connection.
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()

	var fk int
	if err := conn.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fk); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
		return err
	}
	defer func() {
		if fk == 1 {
			_, _ = conn.ExecContext(ctx, "PRAGMA foreign_keys = ON")
		}
	}()

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var seq sql.NullInt64
	_ = tx.QueryRowContext(ctx, "SELECT seq FROM sqlite_sequence WHERE name = 'tags'").Scan(&seq)
	var before int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM tags").Scan(&before); err != nil {
		return err
	}
	brokenBefore, err := countFKViolations(ctx, tx, "item_tags")
	if err != nil {
		return err
	}

	steps := []string{
		`CREATE TABLE tags_multiuser (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id         INTEGER NOT NULL DEFAULT 1,
    name            TEXT NOT NULL,
    color           TEXT NOT NULL DEFAULT '#e2e8f0',
    description     TEXT NOT NULL DEFAULT '',
    lifecycle_state TEXT NOT NULL DEFAULT 'active',
    created_at      TEXT NOT NULL DEFAULT (datetime('now'))
)`,
		`INSERT INTO tags_multiuser (id, user_id, name, color, description, lifecycle_state, created_at)
		 SELECT id, user_id, name, color, description, lifecycle_state, created_at FROM tags`,
		`DROP TABLE tags`,
		`ALTER TABLE tags_multiuser RENAME TO tags`,
	}
	for _, step := range steps {
		if _, err := tx.ExecContext(ctx, step); err != nil {
			return fmt.Errorf("rebuilding the tags table: %w", err)
		}
	}
	if seq.Valid {
		if _, err := tx.ExecContext(ctx, "UPDATE sqlite_sequence SET seq = MAX(seq, ?) WHERE name = 'tags'", seq.Int64); err != nil {
			return err
		}
	}

	var after int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM tags").Scan(&after); err != nil {
		return err
	}
	if after != before {
		return fmt.Errorf("rebuilding the tags table: %d rows before, %d after; nothing was changed", before, after)
	}
	// Only what the rebuild could break is checked: an older database may
	// carry dangling references of its own, which must not stop the start.
	brokenAfter, err := countFKViolations(ctx, tx, "item_tags")
	if err != nil {
		return err
	}
	if brokenAfter > brokenBefore {
		return fmt.Errorf("rebuilding the tags table: item_tags would lose %d tag reference(s); nothing was changed", brokenAfter-brokenBefore)
	}
	return tx.Commit()
}

func countFKViolations(ctx context.Context, tx *sql.Tx, table string) (int, error) {
	rows, err := tx.QueryContext(ctx, fmt.Sprintf("PRAGMA foreign_key_check(%s)", table))
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		n++
	}
	return n, rows.Err()
}
