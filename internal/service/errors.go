package service

import (
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
)

// ErrProjectScopeViolation is returned when a request authenticated with a
// per-run agent PAT (confined to one project) tries to act on a DIFFERENT
// project. Maps to HTTP 403. Human sessions / unscoped PATs never hit this.
var ErrProjectScopeViolation = errors.New("service: action outside run's project scope")

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code == "23505"
	}
	return false
}
