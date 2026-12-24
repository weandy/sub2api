// Command candy-feed consumes one event on stdin from a trusted accounting
// process. It has no HTTP listener and does not initialize the gateway.
package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/candy"
	_ "github.com/lib/pq"
)

func run() error {
	scope := candy.FeedScope{Issuer: os.Getenv("CANDY_FEED_ISSUER"), Subject: os.Getenv("CANDY_FEED_SUBJECT"), A6TokenName: os.Getenv("CANDY_FEED_A6_TOKEN_NAME")}
	id, err := strconv.ParseInt(os.Getenv("CANDY_FEED_ACCOUNT"), 10, 64)
	if err != nil || id <= 0 || os.Getenv("PGDATABASE") == "" || os.Getenv("PGUSER") == "" || os.Getenv("PGHOST") == "" {
		return candy.ErrInvalid
	}
	scope.Account = id
	raw, err := io.ReadAll(io.LimitReader(os.Stdin, (64<<10)+1))
	if err != nil {
		return err
	}
	db, err := sql.Open("postgres", "connect_timeout=5")
	if err != nil {
		return err
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if len(os.Args) == 2 && os.Args[1] == "a6-row" {
		return candy.ImportA6Row(ctx, db, scope, raw)
	}
	if len(os.Args) != 1 {
		return candy.ErrInvalid
	}
	return candy.ImportProbeFeed(ctx, db, scope, raw)
}

func main() {
	err := run()
	switch {
	case err == nil:
		fmt.Println("accepted")
		return
	case errors.Is(err, candy.ErrInvalid):
		fmt.Fprintln(os.Stderr, "invalid feed event or scope")
	case errors.Is(err, candy.ErrConflict):
		fmt.Fprintln(os.Stderr, "unmatched or conflicting evidence")
	default:
		// Never print DSNs, database diagnostics, provider data or payloads.
		fmt.Fprintln(os.Stderr, "billing storage unavailable")
	}
	os.Exit(1)
}
