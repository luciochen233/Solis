package db

import (
	"database/sql"
	"strings"
	"time"
)

// "Last printed": items.label_printed_at holds the UTC time an item's label
// was last sent to the label printer (same text format as created_at), or
// NULL when it never was or the user cleared it. Every query is per user.

// LabelPrintedFormat is the stored text format of label_printed_at.
const LabelPrintedFormat = "2006-01-02 15:04:05"

// LabelPrintedTime parses a stored label_printed_at value (UTC); the zero
// time for NULL or anything unreadable.
func LabelPrintedTime(v sql.NullString) time.Time {
	if !v.Valid {
		return time.Time{}
	}
	t, err := time.ParseInLocation(LabelPrintedFormat, strings.TrimSpace(v.String), time.UTC)
	if err != nil {
		return time.Time{}
	}
	return t
}

// idList is "?, ?, ?" and the ids as arguments after the leading ones.
func idList(ids []int64, lead ...any) (string, []any) {
	marks := make([]string, len(ids))
	args := append([]any{}, lead...)
	for i, id := range ids {
		marks[i] = "?"
		args = append(args, id)
	}
	return strings.Join(marks, ", "), args
}

// MarkLabelsPrinted sets label_printed_at = at on the user's items among ids
// and returns each changed item's value from before (NULL included). Ids that
// are not the user's are left alone and are not in the answer.
func (d *DB) MarkLabelsPrinted(uid int64, ids []int64, at string) (map[int64]sql.NullString, error) {
	prev := map[int64]sql.NullString{}
	if len(ids) == 0 {
		return prev, nil
	}
	tx, err := d.Conn.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	marks, args := idList(ids, uid)
	rows, err := tx.Query("SELECT id, label_printed_at FROM items WHERE user_id = ? AND id IN ("+marks+")", args...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id int64
		var v sql.NullString
		if err := rows.Scan(&id, &v); err != nil {
			rows.Close()
			return nil, err
		}
		prev[id] = v
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	marks, args = idList(ids, at, uid)
	if _, err := tx.Exec("UPDATE items SET label_printed_at = ? WHERE user_id = ? AND id IN ("+marks+")", args...); err != nil {
		return nil, err
	}
	return prev, tx.Commit()
}

// RevertLabelPrinted puts back an item's value from before a print, but only
// while the item still holds the value that print set (setAt): a later print
// or a clear is never undone. Reports whether the row changed.
func (d *DB) RevertLabelPrinted(uid, id int64, prev sql.NullString, setAt string) (bool, error) {
	res, err := d.Conn.Exec("UPDATE items SET label_printed_at = ? WHERE id = ? AND user_id = ? AND label_printed_at = ?", prev, id, uid, setAt)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ClearLabelPrinted sets label_printed_at back to NULL on the user's items
// among ids and returns how many had a value.
func (d *DB) ClearLabelPrinted(uid int64, ids []int64) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	marks, args := idList(ids, uid)
	res, err := d.Conn.Exec("UPDATE items SET label_printed_at = NULL WHERE user_id = ? AND label_printed_at IS NOT NULL AND id IN ("+marks+")", args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
