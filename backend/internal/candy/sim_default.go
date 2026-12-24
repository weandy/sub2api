//go:build !candysim

package candy

import "database/sql"

func ProvideSimulator(_ *sql.DB) *Simulator { return nil }
