package trace

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
)

// OpenDB opens a database like sql.Open(driverName, dsn), but every statement
// run with a context that carries a trace becomes a "db" child span. A span
// records the statement kind (SELECT, INSERT, ...), never the arguments; with
// Configure(WithSQL(SQLRedacted)) it also records the statement with string
// and number literals replaced by "?". The span covers the call to the
// driver, not the iteration over the returned rows. Use the *Context methods
// of database/sql (QueryContext, ExecContext, ...) so the request context
// reaches the driver.
func OpenDB(driverName, dsn string) (*sql.DB, error) {
	probe, err := sql.Open(driverName, dsn)
	if err != nil {
		return nil, err
	}
	drv := probe.Driver()
	probe.Close() // sql.Open does not connect, so nothing is lost
	var inner driver.Connector
	if dc, ok := drv.(driver.DriverContext); ok {
		if inner, err = dc.OpenConnector(dsn); err != nil {
			return nil, err
		}
	} else {
		inner = dsnConnector{dsn: dsn, drv: drv}
	}
	return sql.OpenDB(WrapConnector(inner)), nil
}

// WrapConnector adds tracing to a driver.Connector, for drivers that expose
// one (for example pgx's stdlib.GetConnector) and are opened with sql.OpenDB.
func WrapConnector(c driver.Connector) driver.Connector { return &connector{inner: c} }

type dsnConnector struct {
	dsn string
	drv driver.Driver
}

func (d dsnConnector) Connect(context.Context) (driver.Conn, error) { return d.drv.Open(d.dsn) }
func (d dsnConnector) Driver() driver.Driver                        { return d.drv }

type connector struct{ inner driver.Connector }

func (c *connector) Connect(ctx context.Context) (driver.Conn, error) {
	cn, err := c.inner.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &conn{inner: cn}, nil
}

func (c *connector) Driver() driver.Driver { return c.inner.Driver() }

// ---- statement text ----

// sqlKind returns the upper-case first keyword of a statement.
func sqlKind(q string) string {
	for {
		q = strings.TrimLeft(q, " \t\r\n;(")
		switch {
		case strings.HasPrefix(q, "--"):
			i := strings.IndexByte(q, '\n')
			if i < 0 {
				return "OTHER"
			}
			q = q[i+1:]
		case strings.HasPrefix(q, "/*"):
			i := strings.Index(q, "*/")
			if i < 0 {
				return "OTHER"
			}
			q = q[i+2:]
		default:
			end := 0
			for end < len(q) && (q[end] >= 'a' && q[end] <= 'z' || q[end] >= 'A' && q[end] <= 'Z') {
				end++
			}
			if end == 0 || end > 20 {
				return "OTHER"
			}
			return strings.ToUpper(q[:end])
		}
	}
}

// redactSQL replaces quoted strings and number literals by "?" and cuts the
// result at 300 bytes.
func redactSQL(q string) string {
	var b strings.Builder
	for i := 0; i < len(q) && b.Len() < 300; {
		ch := q[i]
		switch {
		case ch == '\'':
			j := i + 1
			for j < len(q) {
				if q[j] == '\'' {
					if j+1 < len(q) && q[j+1] == '\'' {
						j += 2
						continue
					}
					break
				}
				j++
			}
			b.WriteByte('?')
			i = j + 1
		case ch >= '0' && ch <= '9' && (i == 0 || !isWord(q[i-1])):
			for i < len(q) && (q[i] >= '0' && q[i] <= '9' || q[i] == '.') {
				i++
			}
			b.WriteByte('?')
		default:
			b.WriteByte(ch)
			i++
		}
	}
	return b.String()
}

func isWord(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

func startDB(ctx context.Context, query string) (context.Context, *Span) {
	sc, ok := fromContext(ctx)
	if !ok {
		return ctx, nil
	}
	kind := sqlKind(query)
	attrs := []Attr{{"db.operation", kind}}
	if sc.ts.sqlMode() == SQLRedacted {
		attrs = append(attrs, Attr{"db.statement", redactSQL(query)})
	}
	return startKind(ctx, "db", "db "+kind, attrs)
}

func endDB(sp *Span, err error) {
	if sp == nil {
		return
	}
	if errors.Is(err, driver.ErrSkip) { // the driver declines, database/sql falls back to Prepare
		sp.discard()
		return
	}
	sp.SetError(err)
	sp.End()
}

// ---- driver wrappers ----

type conn struct{ inner driver.Conn }

func (c *conn) Prepare(q string) (driver.Stmt, error) {
	s, err := c.inner.Prepare(q)
	if err != nil {
		return nil, err
	}
	return &stmt{inner: s, query: q}, nil
}

func (c *conn) PrepareContext(ctx context.Context, q string) (driver.Stmt, error) {
	var s driver.Stmt
	var err error
	if pc, ok := c.inner.(driver.ConnPrepareContext); ok {
		s, err = pc.PrepareContext(ctx, q)
	} else {
		s, err = c.inner.Prepare(q)
	}
	if err != nil {
		return nil, err
	}
	return &stmt{inner: s, query: q}, nil
}

func (c *conn) Close() error { return c.inner.Close() }

func (c *conn) Begin() (driver.Tx, error) { //nolint:staticcheck // part of driver.Conn
	return c.BeginTx(context.Background(), driver.TxOptions{})
}

func (c *conn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	ctx2, sp := startKind(ctx, "db", "db BEGIN", []Attr{{"db.operation", "BEGIN"}})
	_ = ctx2
	var tx driver.Tx
	var err error
	if bt, ok := c.inner.(driver.ConnBeginTx); ok {
		tx, err = bt.BeginTx(ctx, opts)
	} else {
		tx, err = c.inner.Begin() //nolint:staticcheck
	}
	endDB(sp, err)
	if err != nil {
		return nil, err
	}
	return &txWrap{inner: tx, ctx: ctx}, nil
}

func (c *conn) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	ex, ok := c.inner.(driver.ExecerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	ctx, sp := startDB(ctx, q)
	res, err := ex.ExecContext(ctx, q, args)
	endDB(sp, err)
	return res, err
}

func (c *conn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	qr, ok := c.inner.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	ctx, sp := startDB(ctx, q)
	rows, err := qr.QueryContext(ctx, q, args)
	endDB(sp, err)
	return rows, err
}

func (c *conn) Ping(ctx context.Context) error {
	if p, ok := c.inner.(driver.Pinger); ok {
		return p.Ping(ctx)
	}
	return nil
}

func (c *conn) ResetSession(ctx context.Context) error {
	if r, ok := c.inner.(driver.SessionResetter); ok {
		return r.ResetSession(ctx)
	}
	return nil
}

func (c *conn) IsValid() bool {
	if v, ok := c.inner.(driver.Validator); ok {
		return v.IsValid()
	}
	return true
}

func (c *conn) CheckNamedValue(nv *driver.NamedValue) error {
	if nc, ok := c.inner.(driver.NamedValueChecker); ok {
		return nc.CheckNamedValue(nv)
	}
	return driver.ErrSkip
}

type txWrap struct {
	inner driver.Tx
	ctx   context.Context
}

func (t *txWrap) Commit() error {
	_, sp := startKind(t.ctx, "db", "db COMMIT", []Attr{{"db.operation", "COMMIT"}})
	err := t.inner.Commit()
	endDB(sp, err)
	return err
}

func (t *txWrap) Rollback() error {
	_, sp := startKind(t.ctx, "db", "db ROLLBACK", []Attr{{"db.operation", "ROLLBACK"}})
	err := t.inner.Rollback()
	endDB(sp, err)
	return err
}

type stmt struct {
	inner driver.Stmt
	query string
}

func (s *stmt) Close() error  { return s.inner.Close() }
func (s *stmt) NumInput() int { return s.inner.NumInput() }

func values(args []driver.NamedValue) []driver.Value {
	out := make([]driver.Value, len(args))
	for i, a := range args {
		out[i] = a.Value
	}
	return out
}

func (s *stmt) Exec(args []driver.Value) (driver.Result, error) { //nolint:staticcheck
	return s.inner.Exec(args) //nolint:staticcheck
}

func (s *stmt) Query(args []driver.Value) (driver.Rows, error) { //nolint:staticcheck
	return s.inner.Query(args) //nolint:staticcheck
}

func (s *stmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	ctx, sp := startDB(ctx, s.query)
	var res driver.Result
	var err error
	if ec, ok := s.inner.(driver.StmtExecContext); ok {
		res, err = ec.ExecContext(ctx, args)
	} else {
		res, err = s.inner.Exec(values(args)) //nolint:staticcheck
	}
	endDB(sp, err)
	return res, err
}

func (s *stmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	ctx, sp := startDB(ctx, s.query)
	var rows driver.Rows
	var err error
	if qc, ok := s.inner.(driver.StmtQueryContext); ok {
		rows, err = qc.QueryContext(ctx, args)
	} else {
		rows, err = s.inner.Query(values(args)) //nolint:staticcheck
	}
	endDB(sp, err)
	return rows, err
}

func (s *stmt) CheckNamedValue(nv *driver.NamedValue) error {
	if nc, ok := s.inner.(driver.NamedValueChecker); ok {
		return nc.CheckNamedValue(nv)
	}
	return driver.ErrSkip
}
