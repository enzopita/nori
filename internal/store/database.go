package store

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"path/filepath"
	"runtime"
)

// database is the file with the data. SQLite writes one transaction at a time, and gives
// up on the others after a while. So each write waits here for its turn instead, for as
// long as its context lets it, and in the order in which they came. The reads wait for
// nothing: they see what was there before the write that is open.
//
// Nothing else has the connections, so whatever writes has its turn. A transaction cannot
// wait for anything but the database, because all the other writes wait for it. That is
// also why it can only write through itself: another write inside it fails.
type database struct {
	reading *sql.DB       // SQLite refuses what would write through it, such as a query with RETURNING
	writing *sql.DB       // has a single connection
	turn    chan struct{} // has an element while a write is open
}

// idleConnections is how many connections of each kind can rest. Each one keeps its cache.
const idleConnections = 1

// openDatabase opens the file at path, which exists.
func openDatabase(path string) (*database, error) {
	// The cache is 256 KiB for each connection. With the 2 MB of SQLite, an app with large
	// files would leave the server with 6 MB more for good.
	pragmas := []string{"busy_timeout(5000)", "journal_mode(WAL)", "foreign_keys(1)", "cache_size(-256)"}
	writing, err := openConnections(path, url.Values{"_pragma": pragmas, "_txlock": {"immediate"}})
	if err != nil {
		return nil, err
	}
	// If its context ends, a transaction can still be undoing what it did when its turn
	// ends. The next one waits for its connection then.
	writing.SetMaxOpenConns(1)
	reading, err := openConnections(path, url.Values{"_pragma": append(pragmas, "query_only(1)")})
	if err != nil {
		return nil, errors.Join(err, writing.Close())
	}
	reading.SetMaxIdleConns(idleConnections)
	return &database{reading: reading, writing: writing, turn: make(chan struct{}, 1)}, nil
}

func openConnections(path string, options url.Values) (*sql.DB, error) {
	dsn := url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: options.Encode()}
	return sql.Open("sqlite", dsn.String())
}

// Close closes the database. The connection that writes is the last one, because it moves
// what SQLite keeps in its other files to the first one.
func (d *database) Close() error { return errors.Join(d.reading.Close(), d.writing.Close()) }

// closeIdle closes the connections that rest, in the order of Close. The next statement
// connects again.
func (d *database) closeIdle() {
	d.reading.SetMaxIdleConns(0)
	d.reading.SetMaxIdleConns(idleConnections)
	d.turn <- struct{}{} // the last connection writes when it closes, and no other one can meanwhile
	defer func() { <-d.turn }()
	d.writing.SetMaxIdleConns(0)
	d.writing.SetMaxIdleConns(idleConnections)
}

// QueryContext reads rows. It cannot write.
func (d *database) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return d.reading.QueryContext(ctx, query, args...)
}

// QueryRowContext reads a row. It cannot write.
func (d *database) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return d.reading.QueryRowContext(ctx, query, args...)
}

// atOneMoment calls read with a transaction in which everything is as it was at one moment,
// whatever others write meanwhile. A read with more than one query needs it, or its answer
// can mix two moments, and so say what was never true. It needs no turn, and no write waits
// for it. But the second file of SQLite grows with what is written until read returns, so
// read must not wait for anything. In a transaction, read is called with that one.
func atOneMoment[T any](ctx context.Context, db querier, read func(querier) (T, error)) (T, error) {
	d, isDatabase := db.(*database)
	if !isDatabase {
		return read(db)
	}
	tx, err := d.reading.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		var nothing T
		return nothing, err
	}
	defer tx.Rollback() //nolint:errcheck // there is nothing to undo
	return read(tx)
}

// ExecContext runs a statement in a transaction of its own.
func (d *database) ExecContext(ctx context.Context, statement string, args ...any) (sql.Result, error) {
	var result sql.Result
	err := d.inTransaction(ctx, func(tx *sql.Tx) (err error) {
		result, err = tx.ExecContext(ctx, statement, args...)
		return err
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// errInside means that the code of a transaction asked for another one.
var errInside = errors.New("a change of the database began another one, which would wait for the first one without end")

// inTransaction waits for its turn to write, and calls do with a transaction. Nothing
// changes if do fails, or if the context ends before that. It returns errInside if do of
// another call called it.
func (d *database) inTransaction(ctx context.Context, do func(*sql.Tx) error) error {
	select {
	case d.turn <- struct{}{}:
	default:
		if isInside() {
			return errInside
		}
		select {
		case d.turn <- struct{}{}:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	defer func() { <-d.turn }()
	tx, err := d.writing.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // it only does something if do panics
	if err := do(tx); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	return tx.Commit()
}

// isInside reports whether the function that calls it is also further up among its callers.
func isInside() bool {
	callers := make([]uintptr, 128) // the code of a transaction is much closer than that
	frames := runtime.CallersFrames(callers[:runtime.Callers(2, callers)])
	caller, more := frames.Next()
	for more {
		var frame runtime.Frame
		if frame, more = frames.Next(); frame.Function == caller.Function {
			return true
		}
	}
	return false
}

// scanFunc reads the columns of a row.
type scanFunc func(...any) error

// collect returns what each row that a query finds has. The function that it gets fills one
// from the columns of its row.
func collect[T any](ctx context.Context, db querier, fill func(*T, scanFunc) error, query string, args ...any) ([]T, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found []T
	for rows.Next() {
		var one T
		if err := fill(&one, rows.Scan); err != nil {
			return nil, err
		}
		found = append(found, one)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return found, nil
}

// onlyColumn fills a value from a row that has nothing else.
func onlyColumn[T any](value *T, scan scanFunc) error { return scan(value) }

// first returns the first one of what was found, or ErrNotFound if there is none.
func first[T any](found []T, err error) (T, error) {
	var none T
	if err != nil {
		return none, err
	}
	if len(found) == 0 {
		return none, ErrNotFound
	}
	return found[0], nil
}
