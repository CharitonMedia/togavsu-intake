package acceptance

import (
	"context"
	"os"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
	"github.com/jackc/pgx/v5"
)

// newCore serializes the public harness's database and cluster-wide role setup
// across both test packages. Use the same lock key and the shared superuser
// database in each package; a lock in the per-test database would not coordinate
// callers. Release it as soon as setup finishes so test bodies can run together.
func newCore(t *testing.T) *coretest.Core {
	t.Helper()
	ctx := context.Background()
	databaseURL := os.Getenv("TOGAVSU_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Fatal("TOGAVSU_TEST_DATABASE_URL is required")
	}
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Rollback also releases the lock when coretest.New calls t.Fatal.
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('togavsu-intake:coretest-setup'))`); err != nil {
		t.Fatal(err)
	}
	return coretest.New(t)
}
