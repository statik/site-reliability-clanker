package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

// writerLock is the key of the advisory lock that one control plane holds on a database
// while it runs. The pool of one connection keeps the order of the writes of one process.
// It does not stop a second process. This lock does.
const writerLock = 7070002

// The keepalives of the session that waits for and holds the writer lock. A control plane
// that stops without closing its session, such as an instance that EC2 stops, leaves the
// session and its lock in PostgreSQL until the server finds that the peer is gone. With the
// defaults of the operating system that takes about two hours, and each new core waited
// until its group replaced it after the grace period of 300 seconds (issue #293).
//
// With these values the server probes a silent peer after keepaliveIdle, then every
// keepaliveInterval, and ends the session after keepaliveCount probes without an answer.
// tcpUserTimeout ends the session when data that the server sent stays without an
// acknowledgement for that long, where the probes do not run: for example the answer to the
// last ping of a holder that stopped. On Linux it also replaces the count of the probes, so
// the server ends a dead session after about tcpUserTimeout. A holder that lost the
// database finds it after a failed ping of watch, within seconds, so it stops before the
// server gives its lock to another control plane.
const (
	keepaliveIdle     = 20 * time.Second
	keepaliveInterval = 10 * time.Second
	keepaliveCount    = 3
	tcpUserTimeout    = 60 * time.Second
)

// sessionSettings are the settings that the session of the lock gives its own connection on
// the server, in the base units of PostgreSQL. Any user can set them for its own session.
// Not idle_session_timeout: it would end a holder that is alive.
var sessionSettings = []Setting{
	{Name: "tcp_keepalives_idle", Want: seconds(keepaliveIdle)},
	{Name: "tcp_keepalives_interval", Want: seconds(keepaliveInterval)},
	{Name: "tcp_keepalives_count", Want: strconv.Itoa(keepaliveCount)},
	{Name: "tcp_user_timeout", Want: strconv.FormatInt(tcpUserTimeout.Milliseconds(), 10)},
}

func seconds(d time.Duration) string { return strconv.Itoa(int(d.Seconds())) }

// writerPoll is how often a control plane that waits tries the lock again. A try that fails
// leaves no request for the lock on the server. A blocked pg_advisory_lock would: a waiter
// that stopped without closing its session could then get the lock, and keep it until the
// keepalives end that session.
const writerPoll = 2 * time.Second

// holderReport is how often a control plane that waits reports the session that holds the
// lock.
const holderReport = time.Minute

// Setting is a setting of the session of the lock: the value that the writer set, and the
// value that PostgreSQL reports for the connection after it. On a platform where a setting
// has no effect, PostgreSQL reports 0.
type Setting struct {
	Name string
	Want string
	Have string
}

// Holder is the session that holds the writer lock, as another session sees it: its
// process, the start of the session, the last change of its state and the address of its
// client. A holder that is alive pings every few seconds, so a LastActive that stays old
// is a holder that stopped. PostgreSQL hides the times and the address of a session of
// another user without the rights to read them; they are then zero.
type Holder struct {
	PID        int
	Since      time.Time
	LastActive time.Time
	Client     string
}

// Writer is the hold of one control plane on its database.
type Writer struct {
	db       *sql.DB
	conn     *sql.Conn
	settings []Setting
	lost     chan struct{}
	stop     context.CancelFunc
}

// HoldWriter takes the writer lock of the database at url and keeps it on a connection of
// its own, with the keepalives of sessionSettings on both ends. While another control plane
// holds the lock, HoldWriter calls waiting with that holder at once and then every minute,
// and waits until the lock is free or ctx ends.
//
// PostgreSQL frees the lock when the connection ends, so a control plane that stops or
// loses the database lets the next one in. The holder must then stop to write: see Lost.
func HoldWriter(ctx context.Context, url string, waiting func(Holder)) (*Writer, error) {
	return holdWriter(ctx, url, waiting, holderReport)
}

func holdWriter(ctx context.Context, url string, waiting func(Holder),
	report time.Duration) (*Writer, error) {
	db, err := openWithKeepalives(url)
	if err != nil {
		return nil, err
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("connect to the database for the writer lock: %w", err)
	}
	settings, err := keepAlive(ctx, conn)
	if err == nil {
		err = waitForLock(ctx, conn, waiting, report)
	}
	if err != nil {
		conn.Close()
		db.Close()
		return nil, err
	}
	watch, stop := context.WithCancel(context.Background())
	w := &Writer{db: db, conn: conn, settings: settings, lost: make(chan struct{}), stop: stop}
	go w.watch(watch, 5*time.Second)
	return w, nil
}

// openWithKeepalives opens the database at url with TCP keepalives on the side of the
// client, the same as those that sessionSettings asks of the server.
func openWithKeepalives(url string) (*sql.DB, error) {
	config, err := pgx.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("open the database for the writer lock: %w", err)
	}
	dialer := &net.Dialer{KeepAliveConfig: net.KeepAliveConfig{Enable: true,
		Idle: keepaliveIdle, Interval: keepaliveInterval, Count: keepaliveCount}}
	config.DialFunc = dialer.DialContext
	return stdlib.OpenDB(*config), nil
}

// keepAlive gives the session of conn the settings of sessionSettings and returns them with
// the values that PostgreSQL reports for the connection.
func keepAlive(ctx context.Context, conn *sql.Conn) ([]Setting, error) {
	settings := make([]Setting, 0, len(sessionSettings))
	for _, setting := range sessionSettings {
		if _, err := conn.ExecContext(ctx, `SELECT set_config($1, $2, false)`, setting.Name,
			setting.Want); err != nil {
			return nil, fmt.Errorf("set %s of the session of the writer lock: %w",
				setting.Name, err)
		}
		err := conn.QueryRowContext(ctx, `SELECT setting FROM pg_settings WHERE name = $1`,
			setting.Name).Scan(&setting.Have)
		if err != nil {
			return nil, fmt.Errorf("read %s of the session of the writer lock: %w",
				setting.Name, err)
		}
		settings = append(settings, setting)
	}
	return settings, nil
}

// waitForLock tries the lock every writerPoll until it gets it or ctx ends. While another
// session holds the lock, it calls waiting with that session at once and then every report.
func waitForLock(ctx context.Context, conn *sql.Conn, waiting func(Holder),
	report time.Duration) error {
	var reported time.Time
	for {
		free, err := tryLock(ctx, conn)
		if err != nil || free {
			return err
		}
		if time.Since(reported) >= report {
			if reported, err = reportHolder(ctx, conn, waiting, reported); err != nil {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for the writer lock: %w", ctx.Err())
		case <-time.After(writerPoll):
		}
	}
}

// tryLock takes the writer lock when it is free, and reports whether it took it.
func tryLock(ctx context.Context, conn *sql.Conn) (bool, error) {
	var free bool
	err := conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock($1)`, writerLock).Scan(&free)
	if err != nil {
		return false, fmt.Errorf("take the writer lock: %w", err)
	}
	return free, nil
}

// reportHolder calls waiting with the session that holds the lock and returns the time of
// that report, or last when no session holds the lock any more.
func reportHolder(ctx context.Context, conn *sql.Conn, waiting func(Holder),
	last time.Time) (time.Time, error) {
	holder, found, err := lockHolder(ctx, conn)
	if err != nil || !found {
		return last, err
	}
	waiting(holder)
	return time.Now(), nil
}

// lockHolder reads the session that holds the writer lock of this database. A key of one
// bigint shows its high half in classid, its low half in objid, and objsubid 1. found is
// false when no session holds the lock, such as after the holder ended its session.
func lockHolder(ctx context.Context, conn *sql.Conn) (Holder, bool, error) {
	var holder Holder
	var since, active sql.NullTime
	err := conn.QueryRowContext(ctx, `SELECT a.pid, a.backend_start, a.state_change,
		COALESCE(host(a.client_addr), '')
		FROM pg_locks l JOIN pg_stat_activity a ON a.pid = l.pid
		WHERE l.locktype = 'advisory' AND l.granted AND l.classid = 0 AND l.objid = $1
			AND l.objsubid = 1
			AND l.database = (SELECT oid FROM pg_database WHERE datname = current_database())`,
		writerLock).Scan(&holder.PID, &since, &active, &holder.Client)
	if errors.Is(err, sql.ErrNoRows) {
		return Holder{}, false, nil
	}
	if err != nil {
		return Holder{}, false, fmt.Errorf("read the session that holds the writer lock: %w",
			err)
	}
	holder.Since, holder.LastActive = since.Time, active.Time
	return holder, true, nil
}

// watch closes lost when the connection that holds the lock no longer answers.
func (w *Writer) watch(ctx context.Context, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			ping, cancel := context.WithTimeout(ctx, every)
			err := w.conn.PingContext(ping)
			cancel()
			if err != nil && ctx.Err() == nil {
				close(w.lost)
				return
			}
		}
	}
}

// Settings returns the keepalives of the session that holds the lock: what the writer set
// and what PostgreSQL reports.
func (w *Writer) Settings() []Setting { return w.settings }

// Lost is closed when the connection that holds the lock broke. Another control plane can
// then take the lock, so the holder must stop. Between the break and the stop, the holder
// can still write for a few seconds: the lock is not a fence around each write.
func (w *Writer) Lost() <-chan struct{} { return w.lost }

// Close gives the lock back: it ends the session that holds it.
func (w *Writer) Close() error {
	w.stop()
	err := w.conn.Close()
	if closeErr := w.db.Close(); err == nil {
		err = closeErr
	}
	return err
}
