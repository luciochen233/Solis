package db

import (
	"crypto/subtle"
	"database/sql"
	"time"
)

// FoundReport is one "I found this item" report submitted from an item's
// public page. Everything the finder's request told us is stored as-is so the
// owner can follow up; nothing here is shown to other guests.
type FoundReport struct {
	ID          int64
	UserID      int64         // the item's owner, who gets the report
	ItemID      sql.NullInt64 // NULL once the item has been permanently deleted
	ItemName    string        // snapshot, so the report still reads well later
	Slug        string
	IP          string
	IPCountry   string
	IPRegion    string
	IPCity      string
	IPLat       sql.NullFloat64 // coarse location derived from the IP address
	IPLon       sql.NullFloat64
	GPSLat      sql.NullFloat64 // precise location, only if the finder shared it
	GPSLon      sql.NullFloat64
	GPSAccuracy sql.NullFloat64 // metres
	Phone       string          // only if the finder entered one
	Email       string          // only if the finder entered one
	Message     string          // free text from the finder, e.g. where to meet
	UserAgent   string
	Emailed     bool
	CreatedAt   time.Time
	// HandledAt is when the owner marked the report handled; NULL means it
	// still needs a look (and counts in the nav).
	HandledAt sql.NullString
	// FollowupToken lets the finder who sent the report add details to it
	// for a short while (the second step of the finder's page). Never shown
	// to the owner, never put in a URL.
	FollowupToken string
	// Followups counts the details added after the report was stored.
	Followups int
	// MailedAt is when the report last went out by mail (NULL: never), so a
	// follow-up after that is mailed as "more details".
	MailedAt sql.NullString
}

// Handled reports whether the owner has marked the report handled.
func (r FoundReport) Handled() bool { return r.HandledAt.Valid }

// sqliteTime is how datetime('now') writes a time (UTC).
const sqliteTime = "2006-01-02 15:04:05"

// migrateFoundReports adds the columns the two-step finder flow and the
// mail's "more details" need to an older database.
func migrateFoundReports(conn *sql.DB) error {
	for _, c := range []struct{ name, ddl string }{
		{"followup_token", "TEXT NOT NULL DEFAULT ''"},
		{"followups", "INTEGER NOT NULL DEFAULT 0"},
		{"mailed_at", "TEXT"},
	} {
		if err := ensureColumn(conn, "found_reports", c.name, c.ddl); err != nil {
			return err
		}
	}
	_, err := conn.Exec("CREATE INDEX IF NOT EXISTS idx_found_reports_slug ON found_reports(slug, created_at)")
	return err
}

const foundReportColumns = `id, item_id, item_name, slug, ip, ip_country, ip_region, ip_city, ip_lat, ip_lon,
       gps_lat, gps_lon, gps_accuracy, phone, email, message, user_agent, emailed, created_at, user_id,
       handled_at, followup_token, followups, mailed_at`

func (d *DB) CreateFoundReport(r *FoundReport) (int64, error) {
	res, err := d.Conn.Exec(`
		INSERT INTO found_reports (
			user_id, item_id, item_name, slug, ip, ip_country, ip_region, ip_city, ip_lat, ip_lon,
			gps_lat, gps_lon, gps_accuracy, phone, email, message, user_agent, followup_token
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.UserID, r.ItemID, r.ItemName, r.Slug, r.IP, r.IPCountry, r.IPRegion, r.IPCity, r.IPLat, r.IPLon,
		r.GPSLat, r.GPSLon, r.GPSAccuracy, r.Phone, r.Email, r.Message, r.UserAgent, r.FollowupToken,
	)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// ListFoundReports returns the user's most recent reports, newest first.
func (d *DB) ListFoundReports(uid int64, limit int) ([]FoundReport, error) {
	return d.listFoundReports(uid, limit, "id DESC")
}

// ListFoundReportsOpenFirst is ListFoundReports with the open reports (not
// handled) first, each part newest first, so the limit never hides an open
// report behind handled ones (the Found reports page).
func (d *DB) ListFoundReportsOpenFirst(uid int64, limit int) ([]FoundReport, error) {
	return d.listFoundReports(uid, limit, "handled_at IS NOT NULL, id DESC")
}

func (d *DB) listFoundReports(uid int64, limit int, order string) ([]FoundReport, error) {
	rows, err := d.Conn.Query(`SELECT `+foundReportColumns+`
		FROM found_reports WHERE user_id = ? ORDER BY `+order+` LIMIT ?`, uid, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanFoundReports(rows)
}

func scanFoundReports(rows *sql.Rows) ([]FoundReport, error) {
	var out []FoundReport
	for rows.Next() {
		var r FoundReport
		var emailed int
		var created string
		if err := rows.Scan(&r.ID, &r.ItemID, &r.ItemName, &r.Slug, &r.IP, &r.IPCountry, &r.IPRegion, &r.IPCity,
			&r.IPLat, &r.IPLon, &r.GPSLat, &r.GPSLon, &r.GPSAccuracy, &r.Phone, &r.Email, &r.Message, &r.UserAgent, &emailed, &created, &r.UserID,
			&r.HandledAt, &r.FollowupToken, &r.Followups, &r.MailedAt); err != nil {
			return nil, err
		}
		r.Emailed = emailed != 0
		r.CreatedAt, _ = time.Parse(sqliteTime, created)
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListUnsentFoundReports returns reports of every user created after since
// that have not been emailed yet, oldest first. Only the mail pump uses it;
// it sends each report to its own user (FoundReport.UserID).
func (d *DB) ListUnsentFoundReports(since time.Time) ([]FoundReport, error) {
	rows, err := d.Conn.Query(`SELECT `+foundReportColumns+`
		FROM found_reports WHERE emailed = 0 AND created_at >= ? ORDER BY id ASC LIMIT 500`,
		since.UTC().Format(sqliteTime))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanFoundReports(rows)
}

// MarkFoundReportEmailed records that a report went out by mail, as it was
// when read (followups = what the mail carried). Details the finder added
// while the mail was being sent bumped followups, so the report stays
// queued and they go out in a mail of their own.
func (d *DB) MarkFoundReportEmailed(id int64, followups int) error {
	_, err := d.Conn.Exec("UPDATE found_reports SET emailed = 1, mailed_at = datetime('now') WHERE id = ? AND followups = ?", id, followups)
	return err
}

func (d *DB) DeleteFoundReport(uid, id int64) error {
	res, err := d.Conn.Exec("DELETE FROM found_reports WHERE id = ? AND user_id = ?", id, uid)
	if err != nil {
		return err
	}
	return oneRow(res)
}

// CountOpenFoundReports counts the user's reports that still need a look
// (handled_at is NULL). It feeds the count beside "Found reports" in the nav.
func (d *DB) CountOpenFoundReports(uid int64) (int, error) {
	var n int
	err := d.Conn.QueryRow("SELECT COUNT(*) FROM found_reports WHERE user_id = ? AND handled_at IS NULL", uid).Scan(&n)
	return n, err
}

// SetFoundReportHandled marks one of the user's reports handled (now) or
// open again. sql.ErrNoRows when the report is not the user's.
func (d *DB) SetFoundReportHandled(uid, id int64, handled bool) error {
	q := "UPDATE found_reports SET handled_at = NULL WHERE id = ? AND user_id = ?"
	if handled {
		q = "UPDATE found_reports SET handled_at = COALESCE(handled_at, datetime('now')) WHERE id = ? AND user_id = ?"
	}
	res, err := d.Conn.Exec(q, id, uid)
	if err != nil {
		return err
	}
	return oneRow(res)
}

// RecentFoundReportFrom returns the newest report about slug sent from ip
// since the given time, or sql.ErrNoRows. A finder who taps twice is shown
// the report already stored instead of a second one.
func (d *DB) RecentFoundReportFrom(slug, ip string, since time.Time) (*FoundReport, error) {
	rows, err := d.Conn.Query(`SELECT `+foundReportColumns+`
		FROM found_reports WHERE slug = ? AND ip = ? AND created_at >= ? ORDER BY id DESC LIMIT 1`,
		slug, ip, since.UTC().Format(sqliteTime))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list, err := scanFoundReports(rows)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, sql.ErrNoRows
	}
	return &list[0], nil
}

// FoundReportByToken returns the report about slug created since the given
// time whose follow-up token is token (compared in constant time), or
// sql.ErrNoRows. A short or empty token never matches.
func (d *DB) FoundReportByToken(slug, token string, since time.Time) (*FoundReport, error) {
	if len(token) < 16 {
		return nil, sql.ErrNoRows
	}
	rows, err := d.Conn.Query(`SELECT `+foundReportColumns+`
		FROM found_reports WHERE slug = ? AND created_at >= ? AND followup_token != '' ORDER BY id DESC LIMIT 200`,
		slug, since.UTC().Format(sqliteTime))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list, err := scanFoundReports(rows)
	if err != nil {
		return nil, err
	}
	for i := range list {
		if subtle.ConstantTimeCompare([]byte(list[i].FollowupToken), []byte(token)) == 1 {
			return &list[i], nil
		}
	}
	return nil, sql.ErrNoRows
}

// FoundDetails are what a finder may add to a report after sending it.
// Only the fields that are set replace what the report has.
type FoundDetails struct {
	Message, Phone, Email string
	GPSLat, GPSLon        sql.NullFloat64
	GPSAccuracy           sql.NullFloat64
}

// AddFoundReportDetails adds details to a report (by id: the caller has
// checked the follow-up token), counts the follow-up and queues the report
// for mail again.
func (d *DB) AddFoundReportDetails(id int64, det FoundDetails) error {
	res, err := d.Conn.Exec(`UPDATE found_reports SET
			message = CASE WHEN ? != '' THEN ? ELSE message END,
			phone   = CASE WHEN ? != '' THEN ? ELSE phone END,
			email   = CASE WHEN ? != '' THEN ? ELSE email END,
			gps_lat = CASE WHEN ? IS NOT NULL THEN ? ELSE gps_lat END,
			gps_lon = CASE WHEN ? IS NOT NULL THEN ? ELSE gps_lon END,
			gps_accuracy = CASE WHEN ? IS NOT NULL THEN ? ELSE gps_accuracy END,
			followups = followups + 1,
			emailed = 0
		WHERE id = ?`,
		det.Message, det.Message, det.Phone, det.Phone, det.Email, det.Email,
		det.GPSLat, det.GPSLat, det.GPSLon, det.GPSLon, det.GPSAccuracy, det.GPSAccuracy, id)
	if err != nil {
		return err
	}
	return oneRow(res)
}
