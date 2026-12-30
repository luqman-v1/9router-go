package db

import (
	"database/sql"
	"errors"
)

// isNoRows reports whether a database read found no row. It matches the sentinel
// through wrapping, which is what a driver or repository helper may return;
// comparing the error directly would turn a wrapped "no row" into a hard error.
func isNoRows(err error) bool {
	return errors.Is(err, sql.ErrNoRows)
}
