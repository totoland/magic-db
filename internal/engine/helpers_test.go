package engine

import "github.com/totoland/sqlmcp/internal/store"

func storeConn(driver, user, dsn string) store.Connection {
	return store.Connection{Driver: driver, User: user, DSN: dsn, Host: "127.0.0.1"}
}
