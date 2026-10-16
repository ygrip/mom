package daemon

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"time"

	"mom/internal/gc"
)

// runPeriodicGC runs gc.Run once per tick received from tickC, until ctx is
// done. The tick channel is a parameter (not a ticker owned internally) so
// tests can drive iterations deterministically instead of waiting on real
// wall-clock intervals.
func runPeriodicGC(ctx context.Context, sqlDB *sql.DB, opts gc.Options, tickC <-chan time.Time, out io.Writer) {
	for {
		select {
		case <-ctx.Done():
			return
		case t := <-tickC:
			result, err := gc.Run(ctx, sqlDB, opts, t)
			if err != nil {
				fmt.Fprintf(out, "daemon: periodic gc failed: %v\n", err)
				continue
			}
			fmt.Fprintf(out, "daemon: periodic gc: %+v\n", result)
		}
	}
}
