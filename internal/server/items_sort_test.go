package server

import (
	"database/sql"
	"net/url"
	"strings"
	"testing"

	"Solis/internal/db"
)

func sortNames(rows []itemRow) string {
	var n []string
	for _, r := range rows {
		n = append(n, r.Name)
	}
	return strings.Join(n, ",")
}

func TestSortItemRows(t *testing.T) {
	mk := func() []itemRow {
		row := func(name, loc, status, bday string, qty int, tags ...string) itemRow {
			it := db.Item{Name: name, Status: status, Quantity: qty}
			if bday != "" {
				it.Birthday = sql.NullString{String: bday, Valid: true}
			}
			for _, tg := range tags {
				it.Tags = append(it.Tags, db.Tag{Name: tg})
			}
			return itemRow{Item: it, LocationPath: loc}
		}
		return []itemRow{
			row("cable", "Desk", "In Storage", "2024-05-01", 3, "Tech"),
			row("Battery", "", "Lost", "", 1),
			row("Adapter", "Attic / Box", "In Use", "2020-01-02", 10, "Camera"),
			row("dongle", "Desk", "In Use", "", 1, "Camera"),
		}
	}
	for _, c := range []struct{ query, want string }{
		{"", "cable,Battery,Adapter,dongle"}, // stored order
		{"sort=name", "Adapter,Battery,cable,dongle"},
		{"sort=name&dir=desc", "dongle,cable,Battery,Adapter"},
		{"sort=location", "Adapter,cable,dongle,Battery"},
		{"sort=location&dir=desc", "cable,dongle,Adapter,Battery"}, // unassigned stays last
		{"sort=status", "Adapter,dongle,cable,Battery"},
		{"sort=tags", "Adapter,dongle,cable,Battery"},
		{"sort=qty&dir=desc", "Adapter,cable,Battery,dongle"},
		{"sort=birthday", "Adapter,cable,Battery,dongle"},
		{"sort=birthday&dir=desc", "cable,Adapter,Battery,dongle"}, // no birthday stays last
		{"sort=nonsense", "cable,Battery,Adapter,dongle"},
	} {
		q, _ := url.ParseQuery(c.query)
		rows := mk()
		st := sortItemRows(rows, q)
		if got := sortNames(rows); got != c.want {
			t.Errorf("%q: %s, want %s", c.query, got, c.want)
		}
		if len(st.Cols) != len(itemSortColumns) {
			t.Errorf("%q: %d header links", c.query, len(st.Cols))
		}
	}
	// The sorted header flips direction and keeps the filters; the others start ascending.
	q, _ := url.ParseQuery("sort=name&status=Lost&view=3")
	st := sortItemRows(mk(), q)
	if c := st.Cols["name"]; c.Aria != "ascending" || c.URL != "/admin/items?dir=desc&sort=name&status=Lost" {
		t.Errorf("name header %+v", c)
	}
	if c := st.Cols["qty"]; c.Aria != "" || c.URL != "/admin/items?sort=qty&status=Lost" {
		t.Errorf("qty header %+v", c)
	}
}
