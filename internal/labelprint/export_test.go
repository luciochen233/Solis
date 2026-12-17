package labelprint

import "time"

// SetClock lets a test in package labelprint_test move a client's clock.
func SetClock(c *Client, now func() time.Time) { c.now = now }
