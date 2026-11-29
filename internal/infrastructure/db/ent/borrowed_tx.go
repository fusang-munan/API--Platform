package ent

import (
	"context"
	"database/sql"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
)

// ClientForSQLTx binds Ent operations to a transaction owned by the caller.
// The caller commits or rolls back all Ent and SQL writes together.
func ClientForSQLTx(tx *sql.Tx) *Client {
	driver := entsql.NewDriver(dialect.Postgres, entsql.Conn{ExecQuerier: tx})
	return NewClient(Driver(borrowedTxDriver{Driver: driver}))
}

type borrowedTxDriver struct {
	dialect.Driver
}

func (d borrowedTxDriver) Tx(context.Context) (dialect.Tx, error) {
	return dialect.NopTx(d), nil
}

func (borrowedTxDriver) Close() error { return nil }
