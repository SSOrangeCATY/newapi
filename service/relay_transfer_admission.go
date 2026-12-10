package service

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/gin-gonic/gin"
	_ "github.com/jackc/pgx/v5/stdlib"
)

var errRelayAdmissionUnavailable = errors.New("relay admission unavailable during account transfer")

const relayAdmissionContextKey = "ptcrys.relay-admission.lease"

var relayAdmissionPool struct {
	once sync.Once
	db   *sql.DB
}

type relayAdmissionLease struct {
	references atomic.Int64
	unlock     func()
}

func (l *relayAdmissionLease) release() {
	if l.references.Add(-1) == 0 {
		l.unlock()
	}
}

func discardAdmissionConn(conn *sql.Conn) {
	// Cancellation or a failed unlock can leave the session lock alive. Never
	// put such a physical connection back into the sql pool.
	_ = conn.Raw(func(any) error { return driver.ErrBadConn })
	_ = conn.Close()
}

// AdmitRelayForTransfer acquires a shared account lock before entering any
// token-authenticated relay handler. Opt-in only. An absent row, wrong mode,
// timeout or unavailable PostgreSQL primary fails closed for this relay path.
func AdmitRelayForTransfer(c *gin.Context, userID int) (func(), error) {
	mode := os.Getenv("PTCRYS_RELAY_ADMISSION_MODE")
	if mode == "" {
		if legacyQQPolicy() != "" {
			return nil, errRelayAdmissionUnavailable
		}
		return func() {}, nil
	}
	if mode != "required" || userID <= 0 || common.BatchUpdateEnabled || !common.UsingMainDatabase(common.DatabaseTypePostgreSQL) {
		return nil, errRelayAdmissionUnavailable
	}
	relayAdmissionPool.once.Do(func() {
		dsn := os.Getenv("PTCRYS_RELAY_ADMISSION_DSN")
		if dsn == "" {
			return
		}
		var err error
		relayAdmissionPool.db, err = sql.Open("pgx", dsn)
		if err != nil {
			return
		}
		relayAdmissionPool.db.SetMaxOpenConns(64)
		relayAdmissionPool.db.SetMaxIdleConns(8)
		relayAdmissionPool.db.SetConnMaxIdleTime(time.Minute)
	})
	if relayAdmissionPool.db == nil {
		return nil, errRelayAdmissionUnavailable
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
	defer cancel()
	conn, err := relayAdmissionPool.db.Conn(ctx)
	if err != nil {
		return nil, errRelayAdmissionUnavailable
	}
	var locked bool
	err = conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock_shared(ptcrys_cutover.relay_admission_key($1::bigint))`, userID).Scan(&locked)
	if err != nil {
		discardAdmissionConn(conn)
		return nil, errRelayAdmissionUnavailable
	}
	if !locked {
		_ = conn.Close()
		return nil, errRelayAdmissionUnavailable
	}
	unlock := func() {
		unlockCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		var released bool
		if conn.QueryRowContext(unlockCtx, `SELECT pg_advisory_unlock_shared(ptcrys_cutover.relay_admission_key($1::bigint))`, userID).Scan(&released) != nil || !released {
			discardAdmissionConn(conn)
			return
		}
		_ = conn.Close()
	}
	var allowed bool
	err = conn.QueryRowContext(ctx, `SELECT ptcrys_cutover.relay_owner_open($1::bigint)`, userID).Scan(&allowed)
	if err != nil || !allowed {
		unlock()
		return nil, errRelayAdmissionUnavailable
	}
	if legacyQQPolicy() != "" {
		if err := checkLegacyQQ(ctx, conn, userID); err != nil {
			unlock()
			return nil, err
		}
	}
	lease := &relayAdmissionLease{unlock: unlock}
	lease.references.Store(1)
	c.Set(relayAdmissionContextKey, lease)
	return lease.release, nil
}

// retainRelayAdmission is invoked synchronously, before scheduling asynchronous
// reservation refunds. The SQL lock survives the HTTP error response until
// this accounting callback has completed, even after the client canceled.
func retainRelayAdmission(c *gin.Context) func() {
	stored, _ := c.Get(relayAdmissionContextKey)
	lease, _ := stored.(*relayAdmissionLease)
	if lease == nil {
		return func() {}
	}
	lease.references.Add(1)
	return lease.release
}
