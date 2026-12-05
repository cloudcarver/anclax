//go:build smoke

package taskcoree2e_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cloudcarver/anclax"
	"github.com/cloudcarver/anclax/pkg/taskcore/ctrl"
	"github.com/cloudcarver/anclax/pkg/taskcore/store"
	"github.com/cloudcarver/anclax/pkg/taskcore/worker"
	"github.com/cloudcarver/anclax/pkg/zcore/model"
	"github.com/cloudcarver/anclax/pkg/zgen/apigen"
	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"
)

func queueTask(tags ...string) *apigen.Task {
	return &apigen.Task{Status: apigen.Pending, Spec: apigen.TaskSpec{Type: "queue-probe", Payload: []byte("{}")}, Attributes: apigen.TaskAttributes{Tags: &tags}}
}

func TestTaskTagQueueSmoke(t *testing.T) {
	withSmokePostgres(t, func(ctx context.Context, m model.ModelInterface) {
		conn, err := pgx.Connect(ctx, smokePostgresDSN())
		require.NoError(t, err)
		defer conn.Close(ctx)
		s := store.NewTaskStore(m)
		control := ctrl.NewWorkerControlPlane(m, nil, s, nil)
		reset := func(t *testing.T) {
			t.Helper()
			require.NoError(t, resetDSTState(ctx, m))
		}
		set := func(t *testing.T, tag string, limit int32) {
			t.Helper()
			require.NoError(t, control.SetTagQueueLimit(ctx, tag, limit))
		}
		push := func(t *testing.T, tags ...string) int32 {
			t.Helper()
			id, err := s.PushTask(ctx, queueTask(tags...))
			require.NoError(t, err)
			return id
		}
		full := func(t *testing.T, tag string, err error) {
			t.Helper()
			var e *store.QueueFullError
			require.ErrorIs(t, err, store.ErrQueueFull)
			require.ErrorAs(t, err, &e)
			require.Equal(t, tag, e.Tag)
		}
		usage := func(t *testing.T, tag string, want int32) {
			t.Helper()
			got, err := control.GetTagQueueUsage(ctx, tag)
			require.NoError(t, err)
			require.Equal(t, want, got.InUse)
		}
		exec := func(t *testing.T, sql string, args ...any) {
			t.Helper()
			_, err := conn.Exec(ctx, sql, args...)
			require.NoError(t, err)
		}

		t.Run("resize_grandfathers_owners_and_reuses_capacity", func(t *testing.T) {
			reset(t)
			a, b, c := push(t, "q"), push(t, "q"), push(t, "q")
			state, err := control.GetTagQueueUsage(ctx, "q")
			require.NoError(t, err)
			require.Nil(t, state.MaxOutstanding)
			set(t, "q", 2)
			set(t, "q", 2)
			usage(t, "q", 3)
			_, err = s.PushTask(ctx, queueTask("q"))
			full(t, "q", err)
			require.NoError(t, s.CancelTask(ctx, a))
			_, err = s.PushTask(ctx, queueTask("q"))
			full(t, "q", err)
			require.NoError(t, s.CancelTask(ctx, b))
			d := push(t, "q", "q")
			usage(t, "q", 2)
			set(t, "q", 0)
			for _, id := range []int32{c, d} {
				require.NoError(t, s.CancelTask(ctx, id))
			}
			usage(t, "q", 0)
			var slots int
			require.NoError(t, conn.QueryRow(ctx, "SELECT count(*) FROM anclax.task_tag_queue_slots WHERE tag='q'").Scan(&slots))
			require.Zero(t, slots)
			_, err = s.PushTask(ctx, queueTask("q"))
			full(t, "q", err)
			set(t, "q", 1)
			push(t, "q")
			require.NoError(t, control.RemoveTagQueueLimit(ctx, "q"))
			push(t, "q")
			set(t, "q", 3)
			usage(t, "q", 2)
			push(t, "q")
		})

		t.Run("multi_tag_atomic_deduplication_and_caller_transaction", func(t *testing.T) {
			reset(t)
			set(t, "a", 1)
			set(t, "z", 1)
			key := "key"
			task := queueTask("z")
			task.UniqueTag = &key
			first, err := s.PushTask(ctx, task)
			require.NoError(t, err)
			task.Attributes.Tags = queueTask("a", "z").Attributes.Tags
			dup, err := s.PushTask(ctx, task)
			require.NoError(t, err)
			require.Equal(t, first, dup)
			tx, err := conn.Begin(ctx)
			require.NoError(t, err)
			defer tx.Rollback(ctx)
			_, err = s.PushTaskWithTx(ctx, tx, queueTask("z", "a", "a"))
			full(t, "z", err)
			id, err := s.PushTaskWithTx(ctx, tx, queueTask("a"))
			require.NoError(t, err)
			require.Positive(t, id)
			require.NoError(t, tx.Commit(ctx))
			usage(t, "a", 1)
			usage(t, "z", 1)
			var count int
			require.NoError(t, conn.QueryRow(ctx, "SELECT count(*) FROM anclax.tasks").Scan(&count))
			require.Equal(t, 2, count)
		})

		t.Run("leases_ready_pause_retag_and_history", func(t *testing.T) {
			reset(t)
			set(t, "a", 1)
			set(t, "z", 0)
			require.NoError(t, control.SetTagConcurrencyLimit(ctx, "a", 1))
			id := push(t, "a", "open")
			for _, state := range []string{"paused", "pending", "ready", "pending"} {
				exec(t, "UPDATE anclax.tasks SET status=$1 WHERE id=$2", state, id)
				usage(t, "a", 1)
			}
			_, err := conn.Exec(ctx, `UPDATE anclax.tasks SET attributes='{"tags":["a","z"]}' WHERE id=$1`, id)
			var dbErr *pgconn.PgError
			require.ErrorAs(t, err, &dbErr)
			require.Equal(t, "P0Q01", dbErr.Code)
			row, err := m.GetTaskByID(ctx, id)
			require.NoError(t, err)
			require.Equal(t, []string{"a", "open"}, *row.Attributes.Tags)
			p, err := worker.NewModelPort(m, uuid.New(), nil, nil, time.Minute, 0)
			require.NoError(t, err)
			running, err := p.ClaimByID(ctx, id, worker.ClaimRequest{AllowStrict: true})
			require.NoError(t, err)
			require.NoError(t, s.CancelTask(ctx, id))
			usage(t, "a", 1)
			_, err = s.PushTask(ctx, queueTask("a"))
			full(t, "a", err)
			require.NoError(t, p.FinalizeTask(ctx, *running, store.ErrTaskCancelled))
			usage(t, "a", 0)
			next := push(t, "a")
			_, err = conn.Exec(ctx, "UPDATE anclax.tasks SET status='pending' WHERE id=$1", id)
			require.ErrorAs(t, err, &dbErr)
			require.Equal(t, "P0Q01", dbErr.Code)
			exec(t, "DELETE FROM anclax.tasks WHERE id=$1", next)
			exec(t, "UPDATE anclax.tasks SET status='pending' WHERE id=$1", id)
			usage(t, "a", 1)
			exec(t, `UPDATE anclax.tasks SET attributes='{"tags":["other"]}' WHERE id=$1`, id)
			usage(t, "a", 0)
			exec(t, `INSERT INTO anclax.tasks(attributes,spec,status) VALUES ('{"tags":["z"]}','{"type":"cancelTaskOnWorker","payload":{}}','pending'),('{"tags":["z"]}','{"type":"probe","payload":{}}','failed')`)
			usage(t, "z", 0)
		})

		t.Run("system_and_business_reclassification", func(t *testing.T) {
			reset(t)
			exec(t, `INSERT INTO anclax.tasks(attributes,spec,status,unique_tag) VALUES ('{"tags":["class"]}','{}','pending','legacy')`)
			set(t, "class", 1)
			usage(t, "class", 1)
			exec(t, `UPDATE anclax.tasks SET spec='{"type":"broadcastCancelTask"}' WHERE unique_tag='legacy'`)
			usage(t, "class", 0)
			id := push(t, "class")
			_, err := conn.Exec(ctx, `UPDATE anclax.tasks SET spec='{"type":"job"}' WHERE unique_tag='legacy'`)
			var dbErr *pgconn.PgError
			require.ErrorAs(t, err, &dbErr)
			require.Equal(t, "P0Q01", dbErr.Code)
			require.NoError(t, s.CancelTask(ctx, id))
			exec(t, `UPDATE anclax.tasks SET spec='{"type":"job"}' WHERE unique_tag='legacy'`)
			usage(t, "class", 1)
		})

		t.Run("retry_reserves_once_and_ends_on_final_attempt", func(t *testing.T) {
			reset(t)
			set(t, "retry", 1)
			task := queueTask("retry")
			task.Attributes.RetryPolicy = &apigen.TaskRetryPolicy{Interval: "1ms", MaxAttempts: 2}
			id, err := s.PushTask(ctx, task)
			require.NoError(t, err)
			p, err := worker.NewModelPort(m, uuid.New(), nil, nil, time.Minute, 0)
			require.NoError(t, err)
			first, err := p.ClaimByID(ctx, id, worker.ClaimRequest{AllowStrict: true})
			require.NoError(t, err)
			require.NoError(t, p.FinalizeTask(ctx, *first, errors.New("temporary failure")))
			row, err := m.GetTaskByID(ctx, id)
			require.NoError(t, err)
			require.Equal(t, "pending", row.Status)
			_, err = s.PushTask(ctx, queueTask("retry"))
			full(t, "retry", err)
			var second *worker.Task
			require.Eventually(t, func() bool {
				second, err = p.ClaimByID(ctx, id, worker.ClaimRequest{AllowStrict: true})
				return err == nil
			}, 3*time.Second, 10*time.Millisecond)
			require.Greater(t, second.LeaseVersion, first.LeaseVersion)
			usage(t, "retry", 1)
			require.NoError(t, p.FinalizeTask(ctx, *second, errors.New("permanent failure")))
			row, err = m.GetTaskByID(ctx, id)
			require.NoError(t, err)
			require.Equal(t, "failed", row.Status)
			usage(t, "retry", 0)
			push(t, "retry")
		})

		t.Run("other_slots_remain_available_and_waits_can_be_cancelled", func(t *testing.T) {
			reset(t)
			set(t, "held", 2)
			require.NoError(t, s.CancelTask(ctx, push(t, "held")))
			tx, err := conn.Begin(ctx)
			require.NoError(t, err)
			defer tx.Rollback(ctx)
			_, err = s.PushTaskWithTx(ctx, tx, queueTask("held"))
			require.NoError(t, err)
			parallel, stop := context.WithTimeout(ctx, 3*time.Second)
			defer stop()
			_, err = s.PushTask(parallel, queueTask("held"))
			require.NoError(t, err)
			waitConn, err := pgx.Connect(ctx, smokePostgresDSN())
			require.NoError(t, err)
			defer waitConn.Close(ctx)
			waitTx, err := waitConn.Begin(ctx)
			require.NoError(t, err)
			defer waitTx.Rollback(ctx)
			_, err = waitTx.Exec(ctx, "SET LOCAL lock_timeout='100ms'")
			require.NoError(t, err)
			_, err = s.PushTaskWithTx(ctx, waitTx, queueTask("held"))
			var dbErr *pgconn.PgError
			require.ErrorAs(t, err, &dbErr)
			require.Equal(t, "55P03", dbErr.Code)
			require.NoError(t, waitTx.Rollback(ctx))

			wait, stopWait := context.WithTimeout(ctx, 100*time.Millisecond)
			defer stopWait()
			_, err = s.PushTask(wait, queueTask("held"))
			require.ErrorIs(t, err, context.DeadlineExceeded)
			require.NotErrorIs(t, err, store.ErrQueueFull)
			// A client deadline may precede the server learning of a disconnect.
			// Commit the outstanding owner so even a still-running request finds
			// the queue full. TRUNCATE then waits for all previous writers.
			require.NoError(t, tx.Commit(ctx))
			usage(t, "held", 2)
			exec(t, "TRUNCATE anclax.tasks CASCADE")
			usage(t, "held", 0)
			push(t, "held")
			push(t, "held")
			_, err = s.PushTask(ctx, queueTask("held"))
			full(t, "held", err)
		})

		t.Run("concurrent_producers_and_duplicate_races", func(t *testing.T) {
			reset(t)
			set(t, "a", 7)
			set(t, "b", 7)
			type result struct {
				id  int32
				err error
			}
			for _, dedup := range []bool{true, false} {
				start := make(chan struct{})
				results := make(chan result, 32)
				for i := range cap(results) {
					go func() {
						<-start
						task := queueTask("a", "b", "b")
						if i%2 == 0 {
							task = queueTask("b", "a")
						}
						key := "duplicate"
						if dedup {
							task.UniqueTag = &key
						}
						id, err := s.PushTask(ctx, task)
						results <- result{id, err}
					}()
				}
				close(start)
				ids := map[int32]bool{}
				rejected := 0
				for range cap(results) {
					r := <-results
					if errors.Is(r.err, store.ErrQueueFull) {
						rejected++
						continue
					}
					require.NoError(t, r.err)
					ids[r.id] = true
				}
				if dedup {
					require.Len(t, ids, 1)
					require.Zero(t, rejected)
				} else {
					require.Len(t, ids, 6)
					require.Equal(t, 26, rejected)
				}
			}
			usage(t, "a", 7)
			usage(t, "b", 7)
		})

		for _, decision := range []string{"commit", "rollback"} {
			t.Run("last_uncommitted_slot_"+decision, func(t *testing.T) {
				reset(t)
				require.NoError(t, s.CancelTask(ctx, push(t, "last"))) // warm the admission group
				set(t, "last", 1)
				tx, err := conn.Begin(ctx)
				require.NoError(t, err)
				defer tx.Rollback(ctx)
				_, err = s.PushTaskWithTx(ctx, tx, queueTask("last"))
				require.NoError(t, err)
				out := make(chan error, 1)
				waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
				go func() {
					_, err := s.PushTask(waitCtx, queueTask("last"))
					out <- err
				}()
				require.Eventually(t, func() bool {
					var waiting bool
					err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_locks WHERE NOT granted AND pg_backend_pid()=ANY(pg_blocking_pids(pid)))").Scan(&waiting)
					return err == nil && waiting
				}, 3*time.Second, 10*time.Millisecond)
				if decision == "commit" {
					require.NoError(t, tx.Commit(ctx))
					full(t, "last", <-out)
				} else {
					require.NoError(t, tx.Rollback(ctx))
					require.NoError(t, <-out)
				}
				usage(t, "last", 1)
			})
		}

		t.Run("activation_racing_enqueue_and_old_snapshot", func(t *testing.T) {
			reset(t)
			tx, err := conn.Begin(ctx)
			require.NoError(t, err)
			defer tx.Rollback(ctx)
			_, err = s.PushTaskWithTx(ctx, tx, queueTask("barrier"))
			require.NoError(t, err)
			done := make(chan error, 1)
			go func() { done <- control.SetTagQueueLimit(ctx, "barrier", 1) }()
			require.Eventually(t, func() bool {
				var waiting bool
				err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks WHERE relation='anclax.tasks'::regclass AND NOT granted)`).Scan(&waiting)
				return err == nil && waiting
			}, 3*time.Second, 10*time.Millisecond)
			require.NoError(t, tx.Commit(ctx))
			require.NoError(t, <-done)
			usage(t, "barrier", 1)
			for _, level := range []pgx.TxIsoLevel{pgx.RepeatableRead, pgx.Serializable} {
				tag := string(level)
				tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: level})
				require.NoError(t, err)
				defer tx.Rollback(ctx)
				_, err = tx.Exec(ctx, "SELECT 1")
				require.NoError(t, err)
				set(t, tag, 0)
				_, err = s.PushTaskWithTx(ctx, tx, queueTask(tag))
				var dbErr *pgconn.PgError
				require.ErrorAs(t, err, &dbErr)
				require.Equal(t, "40001", dbErr.Code)
				require.NoError(t, tx.Rollback(ctx))
				tx, err = conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: level})
				require.NoError(t, err)
				defer tx.Rollback(ctx)
				_, err = s.PushTaskWithTx(ctx, tx, queueTask(tag))
				full(t, tag, err)
				_, err = s.PushTaskWithTx(ctx, tx, queueTask("open"))
				require.NoError(t, err)
				require.NoError(t, tx.Commit(ctx))
			}
		})
	})
}

func TestTaskTagQueueMigrationSmoke(t *testing.T) {
	withSmokePostgres(t, func(ctx context.Context, m model.ModelInterface) {
		src, err := iofs.New(anclax.Migrations, "sql/migrations")
		require.NoError(t, err)
		dsn := strings.Replace(smokePostgresDSN(), "postgres://", "pgx5://", 1) + "&x-migrations-table=anchor_migrations"
		migrations, err := migrate.NewWithSourceInstance("iofs", src, dsn)
		require.NoError(t, err)
		defer migrations.Close()
		conn, err := pgx.Connect(ctx, smokePostgresDSN())
		require.NoError(t, err)
		defer conn.Close(ctx)
		require.NoError(t, migrations.Migrate(16))
		_, err = conn.Exec(ctx, `INSERT INTO anclax.tasks(attributes,spec,status) SELECT '{"tags":["legacy","legacy"]}', '{"type":"old","payload":{}}', s FROM unnest(ARRAY['pending','paused','completed']) s`)
		require.NoError(t, err)
		for range 2 {
			tx, err := conn.Begin(ctx)
			require.NoError(t, err)
			defer tx.Rollback(ctx)
			_, err = tx.Exec(ctx, "LOCK TABLE anclax.tasks IN ROW EXCLUSIVE MODE")
			require.NoError(t, err)
			up := make(chan error, 1)
			go func() { up <- migrations.Migrate(17) }()
			require.Eventually(t, func() bool {
				var waiting bool
				err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM pg_locks WHERE relation='anclax.tasks'::regclass AND NOT granted)").Scan(&waiting)
				return err == nil && waiting
			}, 5*time.Second, 10*time.Millisecond)
			// A version-16 producer can still write task_tags and commit while
			// the migration is waiting for its task-table lock.
			_, err = tx.Exec(ctx, `UPDATE anclax.tasks SET attributes=jsonb_set(attributes, '{tags}', (attributes->'tags') || '["legacy"]'::jsonb) WHERE status='paused'`)
			require.NoError(t, err)
			require.NoError(t, tx.Commit(ctx))
			require.NoError(t, <-up)
			c := ctrl.NewWorkerControlPlane(m, nil, nil, nil)
			require.NoError(t, c.SetTagQueueLimit(ctx, "legacy", 1))
			state, err := c.GetTagQueueUsage(ctx, "legacy")
			require.NoError(t, err)
			require.Equal(t, int32(2), state.InUse)
			_, err = store.NewTaskStore(m).PushTask(ctx, queueTask("legacy"))
			require.ErrorIs(t, err, store.ErrQueueFull)
			require.NoError(t, migrations.Migrate(16))
			var tasks, tags int
			require.NoError(t, conn.QueryRow(ctx, "SELECT (SELECT count(*) FROM anclax.tasks), (SELECT count(*) FROM anclax.task_tags)").Scan(&tasks, &tags))
			require.Equal(t, 3, tasks)
			require.Equal(t, 2, tags)
		}
	})
}
