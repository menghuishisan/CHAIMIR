// Package storeerr defines storage outcomes without exposing a driver or connection.
package storeerr

import (
	"database/sql"
	"errors"
)

// ErrCommitOutcomeUnknown marks a failed commit that may already have taken effect.
var ErrCommitOutcomeUnknown = errors.New("数据库提交结果不明")

// IsMissing also matches pgx.ErrNoRows, which wraps the standard sentinel.
func IsMissing(err error) bool { return errors.Is(err, sql.ErrNoRows) }
