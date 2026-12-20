package db

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

// buildSingleUserDB writes a database with the schema and data of a Solis
// from before users (testdata/schema_single_user.sql is that release's
// schema.sql, byte for byte).
func buildSingleUserDB(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "old.db")
	schema, err := os.ReadFile("testdata/schema_single_user.sql")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	stmts := []string{
		string(schema),
		// What the old migrate() made on first start.
		`INSERT INTO locations (id, name, slug, description) VALUES (1, 'Default Room', 'default-room', 'Default Room for unassigned items')`,
		`INSERT INTO tags (id, name, color, description) VALUES (1, 'Default Room', '#f59e0b', 'Default tag for items in Default Room')`,
		// lucio's data.
		`INSERT INTO locations (id, name, slug, parent_id) VALUES (2, 'Garage', 'garage', NULL)`,
		`INSERT INTO locations (id, name, slug, parent_id, grid_rows, grid_cols) VALUES (3, 'Shelf', 'shelf', 2, 2, 2)`,
		`INSERT INTO locations (id, name, slug, parent_id, grid_row, grid_col) VALUES (4, 'Drawer A1', 'drawer-a1', 3, 0, 0)`,
		`INSERT INTO tags (id, name) VALUES (2, 'Tools')`,
		`INSERT INTO tags (id, name) VALUES (5, 'Fragile')`, // a gap: tags 3 and 4 were deleted once
		`DELETE FROM sqlite_sequence WHERE name = 'tags'`,
		`INSERT INTO sqlite_sequence (name, seq) VALUES ('tags', 7)`,
		`INSERT INTO items (id, name, location_id, birthday) VALUES (10, 'Torque wrench', 4, '2020-01-02')`,
		`INSERT INTO items (id, name, location_id) VALUES (11, 'Vase', 2)`,
		`INSERT INTO item_tags (item_id, tag_id) VALUES (10, 2), (11, 5), (11, 1)`,
		`INSERT INTO links (slug, url, item_id) VALUES ('ab12', '/drawer-a1/ab12', 10)`,
		`INSERT INTO links (slug, url) VALUES ('blog', 'https://example.com/')`,
		`INSERT INTO found_reports (item_id, item_name, slug, message) VALUES (10, 'Torque wrench', 'ab12', 'on the bus')`,
		`INSERT INTO item_short_urls (item_id, remote_slug, short_url, target_url) VALUES (10, 'X1', 'https://g.example/X1', 'http://localhost/s/ab12')`,
	}
	for _, stmt := range stmts {
		if _, err := conn.Exec(stmt); err != nil {
			t.Fatalf("building the old database: %v\n%s", err, stmt)
		}
	}
	if need, err := tagsNeedRebuild(conn); err != nil || !need {
		t.Fatalf("the old database should carry the global tag-name constraint (%v)", err)
	}
	return path
}

func count(t *testing.T, d *DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := d.Conn.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func TestMigrateSingleUserDatabase(t *testing.T) {
	path := buildSingleUserDB(t)

	// Twice: the migration runs on every start and must be a no-op the
	// second time.
	for run := 1; run <= 2; run++ {
		d, err := Open(path)
		if err != nil {
			t.Fatalf("run %d: open: %v", run, err)
		}

		for table, want := range map[string]int{"locations": 4, "tags": 3, "items": 2, "item_tags": 3, "links": 2, "found_reports": 1, "item_short_urls": 1, "users": 1} {
			if got := count(t, d, "SELECT COUNT(*) FROM "+table); got != want {
				t.Errorf("run %d: %s has %d rows, want %d", run, table, got, want)
			}
		}
		for _, table := range ownedTables {
			if got := count(t, d, "SELECT COUNT(*) FROM "+table+" WHERE user_id != 1"); got != 0 {
				t.Errorf("run %d: %d row(s) of %s do not belong to user 1", run, got, table)
			}
		}
		owner, err := d.GetUser(OwnerID)
		if err != nil {
			t.Fatalf("run %d: owner: %v", run, err)
		}
		if owner.DefaultLocationID != 1 || owner.Email != "" {
			t.Errorf("run %d: owner = %+v, want the existing Default Room (1) and no email", run, owner)
		}

		// Ids, tags and the rest survive and read back through the scoped API.
		item, err := d.GetItem(OwnerID, 10)
		if err != nil {
			t.Fatalf("run %d: item 10: %v", run, err)
		}
		if item.Name != "Torque wrench" || item.LocationID.Int64 != 4 || item.ShortSlug != "ab12" || item.Birthday.String != "2020-01-02" {
			t.Errorf("run %d: item 10 = %+v", run, item)
		}
		if len(item.Tags) != 1 || item.Tags[0].ID != 2 || item.Tags[0].Name != "Tools" {
			t.Errorf("run %d: item 10 tags = %+v", run, item.Tags)
		}
		vase, _ := d.GetItem(OwnerID, 11)
		if vase == nil || len(vase.Tags) != 2 {
			t.Errorf("run %d: item 11 lost tags: %+v", run, vase)
		}
		tag, err := d.GetTag(OwnerID, 5)
		if err != nil || tag.Name != "Fragile" {
			t.Errorf("run %d: tag 5 = %+v, %v", run, tag, err)
		}
		if seq := count(t, d, "SELECT seq FROM sqlite_sequence WHERE name = 'tags'"); seq < 7 {
			t.Errorf("run %d: tags AUTOINCREMENT counter went back to %d", run, seq)
		}
		if su, err := d.GetItemShortURL(OwnerID, 10); err != nil || su.RemoteSlug != "X1" {
			t.Errorf("run %d: short url = %+v, %v", run, su, err)
		}
		if reports, err := d.ListFoundReports(OwnerID, 10); err != nil || len(reports) != 1 || reports[0].Message != "on the bus" {
			t.Errorf("run %d: found reports = %+v, %v", run, reports, err)
		}
		drawers, err := d.ListDrawers(OwnerID, 3)
		if err != nil || len(drawers) != 1 || drawers[0].ItemCount != 1 {
			t.Errorf("run %d: drawers = %+v, %v", run, drawers, err)
		}

		// The global "name UNIQUE" is gone, the per-user one is there.
		if need, err := tagsNeedRebuild(d.Conn); err != nil || need {
			t.Errorf("run %d: tags still need a rebuild (%v)", run, err)
		}
		if _, err := d.CreateTag(OwnerID, "Tools", "", ""); err == nil {
			t.Errorf("run %d: a second owner tag named Tools was accepted", run)
		}
		d.Close()
	}
}

func TestSyncUsers(t *testing.T) {
	path := buildSingleUserDB(t)
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	specs := []UserSpec{
		{Email: "Owner@Example.com", Name: "Owner"},
		{Email: "second@example.com", Name: "Second", FoundContact: "call 123", FoundNotifyTo: "second-found@example.com"},
	}
	for i := 0; i < 2; i++ {
		if err := d.SyncUsers(specs); err != nil {
			t.Fatalf("sync %d: %v", i, err)
		}
	}
	owner, _ := d.GetUserByEmail("owner@example.com")
	if owner == nil || owner.ID != OwnerID || owner.DefaultLocationID != 1 {
		t.Fatalf("owner = %+v", owner)
	}
	second, err := d.GetUserByEmail("SECOND@example.com")
	if err != nil || second.ID == OwnerID || second.FoundContact != "call 123" || second.FoundNotifyTo != "second-found@example.com" {
		t.Fatalf("second = %+v, %v", second, err)
	}
	if count(t, d, "SELECT COUNT(*) FROM users") != 2 {
		t.Fatalf("users were duplicated")
	}

	// The second user starts with a Default Room and its tag of her own; the
	// room's slug is free in the shared namespace.
	room, err := d.GetLocation(second.ID, second.DefaultLocationID)
	if err != nil || room.Name != "Default Room" || room.Slug == "default-room" {
		t.Fatalf("second's room = %+v, %v", room, err)
	}
	if _, err := d.GetTagByName(second.ID, "Default Room"); err != nil {
		t.Fatalf("second has no Default Room tag: %v", err)
	}
	// Same tag and location names as the owner are fine.
	if _, err := d.CreateTag(second.ID, "Tools", "", ""); err != nil {
		t.Fatalf("second cannot have a tag Tools: %v", err)
	}
	garage, err := d.CreateLocation(second.ID, "Garage", "", sql.NullInt64{}, "")
	if err != nil || garage.Slug == "garage" {
		t.Fatalf("second's Garage = %+v, %v", garage, err)
	}

	// Reordering the owner away from the first entry is refused.
	if err := d.SyncUsers([]UserSpec{specs[1], specs[0]}); err == nil {
		t.Fatalf("owner moved off the first entry without an error")
	}
	if err := d.SyncUsers([]UserSpec{{Email: "someone-else@example.com"}}); err == nil {
		t.Fatalf("a new first entry took over user 1")
	}
	// Dropping a user from the config deletes nothing.
	if err := d.SyncUsers(specs[:1]); err != nil {
		t.Fatal(err)
	}
	if _, err := d.GetUser(second.ID); err != nil {
		t.Fatalf("second was deleted: %v", err)
	}
}

func TestCrossUserWritesRefused(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "x.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.SyncUsers([]UserSpec{{Email: "a@example.com"}, {Email: "b@example.com"}}); err != nil {
		t.Fatal(err)
	}
	b, _ := d.GetUserByEmail("b@example.com")
	aLoc, _ := d.CreateLocation(OwnerID, "A room", "", sql.NullInt64{}, "")
	aTag, _ := d.CreateTag(OwnerID, "A tag", "", "")
	aItem, err := d.CreateItem(OwnerID, &Item{Name: "A thing", Quantity: 1, Status: "In Use", LocationID: sql.NullInt64{Int64: aLoc.ID, Valid: true}}, []int64{aTag.ID})
	if err != nil {
		t.Fatal(err)
	}
	bLoc := sql.NullInt64{Int64: b.DefaultLocationID, Valid: true}

	if _, err := d.CreateItem(b.ID, &Item{Name: "x", LocationID: sql.NullInt64{Int64: aLoc.ID, Valid: true}}, nil); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("item in another user's location: %v", err)
	}
	if _, err := d.CreateItem(b.ID, &Item{Name: "x", LocationID: bLoc}, []int64{aTag.ID}); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("item with another user's tag: %v", err)
	}
	if err := d.MoveItemLocation(OwnerID, aItem.ID, b.DefaultLocationID); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("move into another user's location: %v", err)
	}
	if err := d.MoveItemLocation(b.ID, aItem.ID, b.DefaultLocationID); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("move of another user's item: %v", err)
	}
	if err := d.MoveLocationParent(b.ID, b.DefaultLocationID, aLoc.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("location under another user's parent: %v", err)
	}
	if _, err := d.CreateLocation(b.ID, "x", "", sql.NullInt64{Int64: aLoc.ID, Valid: true}, ""); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("new location under another user's parent: %v", err)
	}
	if _, err := d.CreateLink(b.ID, "zz99", "/x", "admin", sql.NullInt64{Int64: aItem.ID, Valid: true}); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("link to another user's item: %v", err)
	}
	item, err := d.GetItem(OwnerID, aItem.ID)
	if err != nil || item.LocationID.Int64 != aLoc.ID || len(item.Tags) != 1 {
		t.Errorf("A's item changed: %+v, %v", item, err)
	}
}
