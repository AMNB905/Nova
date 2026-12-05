// Package testdb supplies a tiny, network-free database/sql driver for tests.
package testdb

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"sync"
	"sync/atomic"
)

type Event struct {
	Conn        int
	Kind, Query string
	Args        []driver.NamedValue
}
type Reply struct {
	Columns  []string
	Rows     [][]driver.Value
	Affected int64
}
type Handler func(Event) (Reply, error)
type Script struct {
	mu     sync.Mutex
	events []Event
	Handle Handler
	next   atomic.Int64
}

func Open(h Handler) (*sql.DB, *Script) { s := &Script{Handle: h}; return sql.OpenDB(&connector{s}), s }
func (s *Script) Events() []Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Event(nil), s.events...)
}
func (s *Script) call(e Event) (Reply, error) {
	s.mu.Lock()
	s.events = append(s.events, e)
	s.mu.Unlock()
	if s.Handle == nil {
		return Reply{}, errors.New("testdb: unexpected operation")
	}
	return s.Handle(e)
}

type connector struct{ s *Script }

func (c *connector) Connect(context.Context) (driver.Conn, error) {
	return &conn{s: c.s, id: int(c.s.next.Add(1))}, nil
}
func (c *connector) Driver() driver.Driver { return drv{c.s} }

type drv struct{ s *Script }

func (d drv) Open(string) (driver.Conn, error) {
	return (&connector{d.s}).Connect(context.Background())
}

type conn struct {
	s  *Script
	id int
}

func (c *conn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("testdb: prepared statements unsupported")
}
func (c *conn) Close() error              { _, e := c.s.call(Event{Conn: c.id, Kind: "close"}); return e }
func (c *conn) Begin() (driver.Tx, error) { return c.BeginTx(context.Background(), driver.TxOptions{}) }
func (c *conn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	_, e := c.s.call(Event{Conn: c.id, Kind: "begin"})
	return &tx{c}, e
}
func (c *conn) ExecContext(ctx context.Context, q string, a []driver.NamedValue) (driver.Result, error) {
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	r, e := c.s.call(Event{Conn: c.id, Kind: "exec", Query: q, Args: a})
	return driver.RowsAffected(r.Affected), e
}
func (c *conn) QueryContext(ctx context.Context, q string, a []driver.NamedValue) (driver.Rows, error) {
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	r, e := c.s.call(Event{Conn: c.id, Kind: "query", Query: q, Args: a})
	return &rows{r: r}, e
}

type tx struct{ c *conn }

func (t *tx) Commit() error   { _, e := t.c.s.call(Event{Conn: t.c.id, Kind: "commit"}); return e }
func (t *tx) Rollback() error { _, e := t.c.s.call(Event{Conn: t.c.id, Kind: "rollback"}); return e }

type rows struct {
	r Reply
	i int
}

func (r *rows) Columns() []string { return r.r.Columns }
func (r *rows) Close() error      { return nil }
func (r *rows) Next(dst []driver.Value) error {
	if r.i >= len(r.r.Rows) {
		return io.EOF
	}
	copy(dst, r.r.Rows[r.i])
	r.i++
	return nil
}
