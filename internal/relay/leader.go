package relay

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	// AdvisoryLockKey is the session advisory lock id from database.md.
	AdvisoryLockKey int64 = 727274
	// LeaderInterval is the follower retry and leader heartbeat interval.
	LeaderInterval = 2 * time.Second

	heartbeatTimeout = time.Second
	unlockTimeout    = 2 * time.Second
	leadDrainTimeout = 12 * time.Second
)

const (
	queryTryLock  = "SELECT pg_try_advisory_lock($1)"
	queryHeldLock = "SELECT EXISTS (SELECT 1 FROM pg_locks WHERE locktype = 'advisory' AND objid = $1 AND granted AND pid = pg_backend_pid())"
	queryUnlock   = "SELECT pg_advisory_unlock($1)"
)

// Leader elects one publisher with a session advisory lock. The lock lives
// on a dedicated *pgx.Conn: a pool could move it to another connection and
// leave it stuck. lead is started whenever leadership is acquired and its
// context is canceled as soon as leadership is lost or ctx is canceled.
type Leader struct {
	dsn      string
	key      int64
	interval time.Duration
	m        *Metrics
	log      *slog.Logger
}

// NewLeader builds a Leader. A zero key or interval uses the contract defaults.
func NewLeader(dsn string, key int64, interval time.Duration, m *Metrics, log *slog.Logger) *Leader {
	if key == 0 {
		key = AdvisoryLockKey
	}
	if interval <= 0 {
		interval = LeaderInterval
	}
	return &Leader{dsn: dsn, key: key, interval: interval, m: m, log: log}
}

// Run reconnects and retries until ctx is canceled. It only tries the lock
// again after the previous lead callback has returned.
func (l *Leader) Run(ctx context.Context, lead func(context.Context)) error {
	b := &backoff{}
	for ctx.Err() == nil {
		conn, err := pgx.Connect(ctx, l.dsn)
		if err != nil {
			l.m.addError("connect")
			l.log.Warn("relay: leadership connection failed", "error", err)
			if !wait(ctx, b.next()) {
				return nil
			}
			continue
		}
		l.hold(ctx, conn, lead)

		closeCtx, cancel := context.WithTimeout(context.Background(), unlockTimeout)
		if err := conn.Close(closeCtx); err != nil {
			l.log.Warn("relay: close leadership connection", "error", err)
		}
		cancel()
		if ctx.Err() != nil || !wait(ctx, b.next()) {
			return nil
		}
	}
	return nil
}

// hold tries the lock (first attempt immediate, then every interval) and
// owns the connection until leadership is lost or ctx is canceled.
func (l *Leader) hold(ctx context.Context, conn *pgx.Conn, lead func(context.Context)) {
	ticker := time.NewTicker(l.interval)
	defer ticker.Stop()
	immediate := make(chan struct{}, 1)
	immediate <- struct{}{}
	pid := conn.PgConn().PID()

	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case <-immediate:
		case <-ticker.C:
		}

		qctx, cancel := context.WithTimeout(ctx, heartbeatTimeout)
		var ok bool
		err := conn.QueryRow(qctx, queryTryLock, l.key).Scan(&ok)
		cancel()
		if err != nil || !ok {
			l.m.addError("connect")
			if err != nil {
				l.log.Warn("relay: advisory lock attempt failed", "pid", pid, "error", err)
				// A timed out or broken query leaves the session unusable.
				return
			}
			continue
		}

		l.m.setLeader(true)
		l.m.leaderChange("acquired")
		l.log.Info("relay: acquired leadership", "pid", pid)
		lost := l.session(ctx, conn, lead, ticker, pid)
		l.m.setLeader(false)
		if lost {
			l.m.leaderChange("lost")
		} else {
			// Explicit unlock so a follower takes over at once instead of
			// waiting for Postgres to notice the closed session.
			l.log.Info("relay: releasing leadership on shutdown", "pid", pid)
			l.unlock(conn, pid)
		}
		return
	}
}

// session runs lead and heartbeats until the lock is lost or ctx is canceled.
// It returns true when leadership was lost (a new connection is needed) and
// false on a clean shutdown (the lock was released explicitly).
func (l *Leader) session(ctx context.Context, conn *pgx.Conn, lead func(context.Context), ticker *time.Ticker, pid uint32) bool {
	leadCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		if lead != nil {
			lead(leadCtx)
		}
	}()

	for {
		if ctx.Err() != nil {
			cancel()
			l.awaitLead(done)
			return false
		}
		select {
		case <-ctx.Done():
			cancel()
			l.awaitLead(done)
			return false
		case <-ticker.C:
			// Never call pg_try_advisory_lock again while leader: session
			// locks are reentrant and the counter would grow. Check the
			// session and the lock through pg_locks instead.
			qctx, qcancel := context.WithTimeout(ctx, heartbeatTimeout)
			var held bool
			err := conn.QueryRow(qctx, queryHeldLock, l.key).Scan(&held)
			qcancel()
			if err != nil || !held {
				l.m.addError("heartbeat")
				l.log.Warn("relay: lost leadership", "pid", pid, "held", held, "error", err)
				cancel()
				l.awaitLead(done)
				return true
			}
		}
	}
}

func (l *Leader) awaitLead(done <-chan struct{}) {
	waitCtx, cancelWait := context.WithTimeout(context.Background(), leadDrainTimeout)
	defer cancelWait()
	select {
	case <-done:
	case <-waitCtx.Done():
		l.log.Warn("relay: lead did not stop before the deadline")
	}
}

func (l *Leader) unlock(conn *pgx.Conn, pid uint32) {
	unlockCtx, cancel := context.WithTimeout(context.Background(), unlockTimeout)
	defer cancel()
	if _, err := conn.Exec(unlockCtx, queryUnlock, l.key); err != nil {
		l.log.Warn("relay: advisory unlock failed", "pid", pid, "error", err)
	}
}
