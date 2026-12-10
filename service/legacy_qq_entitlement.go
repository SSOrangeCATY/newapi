package service

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"sync"
	"time"
)

// ErrLegacyQQVerificationRequired tells a valid migrated user to use the same
// QQ group verification process as on Sub2API. No QQ ID is sent to New API.
var ErrLegacyQQVerificationRequired = errors.New("QQ group verification required")

var legacyQQPool struct {
	once sync.Once
	db   *sql.DB
}

func legacyQQPolicy() string { return os.Getenv("PTCRYS_LEGACY_QQ_POLICY") }

func checkLegacyQQ(ctx context.Context, local *sql.Conn, targetID int) error {
	if legacyQQPolicy() != "required" {
		return errRelayAdmissionUnavailable
	}
	legacyQQPool.once.Do(func() {
		dsn := os.Getenv("PTCRYS_LEGACY_QQ_INTROSPECTION_DSN")
		if dsn == "" {
			return
		}
		var err error
		legacyQQPool.db, err = sql.Open("pgx", dsn)
		if err != nil {
			return
		}
		legacyQQPool.db.SetMaxOpenConns(12)
		legacyQQPool.db.SetMaxIdleConns(3)
		legacyQQPool.db.SetConnMaxIdleTime(time.Minute)
	})
	if legacyQQPool.db == nil {
		return errRelayAdmissionUnavailable
	}
	var subject int64
	var epoch string
	if local.QueryRowContext(ctx, `SELECT subject_id,epoch::text FROM ptcrys_cutover.relay_owner_identity($1::bigint)`, targetID).Scan(&subject, &epoch) != nil || subject <= 0 {
		return errRelayAdmissionUnavailable
	}
	var decision string
	if legacyQQPool.db.QueryRowContext(ctx, `SELECT ptcrys_welfare.relay_entitlement($1::bigint,$2::uuid,$3::bigint)`, subject, epoch, targetID).Scan(&decision) != nil {
		return errRelayAdmissionUnavailable
	}
	switch decision {
	case "allowed":
		return nil
	case "verification_required":
		return ErrLegacyQQVerificationRequired
	default:
		return errRelayAdmissionUnavailable
	}
}
