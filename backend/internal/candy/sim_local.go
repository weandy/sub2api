//go:build candysim

package candy

import (
	"context"
	"database/sql"
	"time"
)

func newSimulator(db *sql.DB) *Simulator { return &Simulator{db: db} }

// Opt-in builds still require a dedicated local database. Verify the connection
// itself so a misleading configuration string cannot enable the runner.
func ProvideSimulator(db *sql.DB) *Simulator {
	if db == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var local bool
	err := db.QueryRowContext(ctx, `SELECT current_database() ~ '^candy_sim_[a-z0-9_]+$'
 AND inet_server_addr() IN ('127.0.0.1'::inet,'::1'::inet)
 AND inet_client_addr() IN ('127.0.0.1'::inet,'::1'::inet)`).Scan(&local)
	if err != nil || !local {
		return nil
	}
	return newSimulator(db)
}
