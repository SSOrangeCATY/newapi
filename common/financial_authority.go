package common

import (
	"errors"
	"os"
	"strings"
)

// FinancialPostgresAuthority opts the migration instance into synchronous
// PostgreSQL wallet and token quota reads/conditional writes. Redis remains
// available for sessions, limits and non-financial caches.
func FinancialPostgresAuthority() bool {
	return os.Getenv("PTCRYS_FINANCIAL_AUTHORITY") == "postgres"
}

func ValidateFinancialAuthority() error {
	mode := os.Getenv("PTCRYS_FINANCIAL_AUTHORITY")
	if mode == "" {
		return nil
	}
	if mode != "postgres" || !UsingMainDatabase(DatabaseTypePostgreSQL) || BatchUpdateEnabled {
		return errors.New("financial authority requires PostgreSQL and synchronous updates")
	}
	if batch := strings.ToLower(strings.TrimSpace(os.Getenv("BATCH_UPDATE_ENABLED"))); batch != "" && batch != "false" {
		return errors.New("financial authority requires BATCH_UPDATE_ENABLED=false")
	}
	return nil
}
