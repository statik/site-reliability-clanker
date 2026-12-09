package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgconn/ctxwatch"
	"github.com/jackc/pgx/v5/stdlib"
)

// writerLock is the key of the advisory lock that one control plane holds on a database
// while it runs. The session that holds it runs all the statements of the control plane, so
// that a second process cannot write, also not one that lost the lock (see Writer).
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
// the server ends a dead session after about tcpUserTimeout. A dead session also ends the
// transactions of the control plane and their row locks, because every statement runs on it.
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

// Timeouts of the session of the lock. pingTimeout bounds a ping of the watch and of
// Unwritable. cancelGrace is how long a statement whose context ended may wait for the answer
// to its cancel request before the connection closes: a request that its client left must not
// end the session, and with it the lock (the default of pgx closes the connection at once).
// connectTimeout bounds a connection to a server that does not answer.
const (
	pingTimeout    = 5 * time.Second
	cancelGrace    = 5 * time.Second
	connectTimeout = 10 * time.Second
)

// ErrWriterLost is the error of each statement on the database of a Writer after the session
// that holds the lock ended.
var ErrWriterLost = errors.New("the session that held the writer lock of the database ended; " +
	"this control plane writes again only on a new session that holds the lock")

// ErrWaitEnded is the error of HoldWriter when the session that waited for the lock ended
// before it got the lock, such as at a restart of the database.
var ErrWaitEnded = errors.New("the session that waited for the writer lock ended")

// Writer is the hold of one control plane on its database: one session that holds the
// writer lock and runs every statement of the control plane.
//
// The pool of the Writer has that one session and never opens another one: a statement after
// the end of the session fails with ErrWriterLost. So each statement runs on a session that
// holds the lock, and a control plane that lost the lock cannot write while another one holds
// it. That is the fence around each write. A control plane that lost its session takes the
// lock again with a new Writer.
//
// A transaction must not begin on a context that can end before it commits, such as the
// context of a request: database/sql rolls it back on that context when it ends, the rollback
// fails, and pgx then closes the session, so the control plane loses the lock.
type Writer struct {
	db       *sql.DB
	settings []Setting
	// connected is set by the first connection of the pool, the session of the lock.
	connected atomic.Bool
	// checked is the time of the last check of the watch, in Unix nanoseconds.
	checked atomic.Int64
	lost    chan struct{}
	lose    sync.Once
	stop    context.CancelFunc
}

// HoldWriter takes the writer lock of the database at url, with the keepalives of
// sessionSettings on both ends of its session, and applies the schema. While another control
// plane holds the lock, HoldWriter calls waiting with that holder at once and then every
// minute, and waits until the lock is free or ctx ends.
//
// PostgreSQL frees the lock when the session ends, so a control plane that stops or loses the
// database lets the next one in. See Lost and DB.
func HoldWriter(ctx context.Context, url string, waiting func(Holder)) (*Writer, error) {
	return holdWriter(ctx, url, waiting, holderReport)
}

func holdWriter(ctx context.Context, url string, waiting func(Holder),
	report time.Duration) (*Writer, error) {
	w := &Writer{lost: make(chan struct{})}
	db, err := w.open(url)
	if err != nil {
		return nil, err
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("connect to the database for the writer lock: %w", err)
	}
	w.settings, err = keepAlive(ctx, conn)
	if err == nil {
		err = waitForLock(ctx, conn, waiting, report)
		if err != nil && ctx.Err() == nil {
			err = fmt.Errorf("%w: %w", ErrWaitEnded, err)
		}
	}
	// The session goes back to the pool and keeps the lock there.
	if closeErr := conn.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = applySchema(ctx, db)
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	w.db = db
	w.checked.Store(time.Now().UnixNano())
	watch, stop := context.WithCancel(context.Background())
	w.stop = stop
	go w.watch(watch)
	return w, nil
}

// open returns the pool of the Writer: one session, with TCP keepalives on the side of the
// client the same as those that sessionSettings asks of the server.
func (w *Writer) open(url string) (*sql.DB, error) {
	config, err := pgx.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("open the database for the writer lock: %w", err)
	}
	dialer := &net.Dialer{KeepAliveConfig: net.KeepAliveConfig{Enable: true,
		Idle: keepaliveIdle, Interval: keepaliveInterval, Count: keepaliveCount}}
	config.DialFunc = dialer.DialContext
	if config.ConnectTimeout == 0 {
		config.ConnectTimeout = connectTimeout
	}
	config.BuildContextWatcherHandler = func(conn *pgconn.PgConn) ctxwatch.Handler {
		return &pgconn.CancelRequestContextWatcherHandler{Conn: conn, DeadlineDelay: cancelGrace}
	}
	// No ping before the reuse of the session: pgx closes a session whose ping fails, also
	// on a context of the caller that ended. The watch pings instead.
	db := stdlib.OpenDB(*config, stdlib.OptionBeforeConnect(w.firstSession),
		stdlib.OptionShouldPing(func(context.Context, stdlib.ShouldPingParams) bool {
			return false
		}))
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	return db, nil
}

// firstSession lets the pool connect once. Each later connection would be a session without
// the lock: the session of the lock ended.
func (w *Writer) firstSession(context.Context, *pgx.ConnConfig) error {
	if w.connected.CompareAndSwap(false, true) {
		return nil
	}
	w.end()
	return ErrWriterLost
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

// watch pings the session of the lock every writerPoll and ends the Writer when the session
// ended or does not answer.
func (w *Writer) watch(ctx context.Context) {
	ticker := time.NewTicker(writerPoll)
	defer ticker.Stop()
	var silent time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-w.lost:
			return
		case <-ticker.C:
		}
		alive := w.answers(ctx, &silent)
		w.checked.Store(time.Now().UnixNano())
		if !alive {
			w.end()
			return
		}
	}
}

// answers pings the session of the lock. A ping that fails ends the session: pgx closes it.
// A ping that waits for the pool, while a statement runs on the session, is not an answer
// either; *silent is the start of such waits. After tcpUserTimeout of them the server has
// ended a session that does not answer, so it counts as ended.
func (w *Writer) answers(ctx context.Context, silent *time.Time) bool {
	ping, cancel := context.WithTimeout(ctx, pingTimeout)
	err := w.db.PingContext(ping)
	cancel()
	switch {
	case err == nil || ctx.Err() != nil:
		*silent = time.Time{}
		return true
	case !errors.Is(err, context.DeadlineExceeded):
		return false
	case silent.IsZero():
		*silent = time.Now()
	}
	return time.Since(*silent) < tcpUserTimeout
}

func (w *Writer) end() { w.lose.Do(func() { close(w.lost) }) }

// Checked returns when the watch last checked the session of the lock, whatever it found: the
// watch makes progress while this time moves. It is the time of the lock before the first
// check.
func (w *Writer) Checked() time.Time { return time.Unix(0, w.checked.Load()) }

// DB returns the database of the control plane: the pool of the one session that holds the
// lock. After the end of that session each statement fails.
func (w *Writer) DB() *sql.DB { return w.db }

// Settings returns the keepalives of the session that holds the lock: what the writer set
// and what PostgreSQL reports.
func (w *Writer) Settings() []Setting { return w.settings }

// Lost is closed when the session that holds the lock ended or stopped to answer, such as at
// a restart of the database. Another control plane can then take the lock. The statements of
// the Writer fail from then on, so the control plane must stop its work and take the lock
// again with a new Writer.
func (w *Writer) Lost() <-chan struct{} { return w.lost }

// Close gives the lock back: it ends the session that holds it.
func (w *Writer) Close() error {
	w.stop()
	return w.db.Close()
}
