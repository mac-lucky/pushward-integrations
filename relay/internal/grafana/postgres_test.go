//go:build integration

package grafana

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/mac-lucky/pushward-integrations/relay/internal/state"
	"github.com/mac-lucky/pushward-integrations/shared/text"
)

// The groups of an alert name keep their records in rows of their own in
// Postgres as well, behind the key hashing the relay runs with, so webhooks of
// two groups at the same moment keep both.
func TestGroupsOfOneNamePostingAtOnceOnPostgres(t *testing.T) {
	ctx := context.Background()
	ctr, err := postgres.Run(ctx,
		"postgres:16-alpine",
		postgres.WithDatabase("relay_test"),
		postgres.WithUsername("test"),
		postgres.WithPassword("test"),
		postgres.BasicWaitStrategies(),
	)
	testcontainers.CleanupContainer(t, ctr)
	if err != nil {
		t.Fatal("start postgres container:", err)
	}
	dsn, err := ctr.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal("connection string:", err)
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("pgxpool:", err)
	}
	t.Cleanup(pool.Close)
	pg, err := state.NewPostgresStore(ctx, pool)
	if err != nil {
		t.Fatal("new postgres store:", err)
	}
	store := state.KeyHashing(pg)

	for _, seq := range atOnceSequences {
		t.Run(seq.name, func(t *testing.T) {
			for range 10 {
				if err := store.DeleteGroup(ctx, "grafana", testKey, text.SlugHash("grafana", "X", 6)); err != nil {
					t.Fatal(err)
				}
				testPostingAtOnce(t, store, seq.steps)
			}
		})
	}
}
