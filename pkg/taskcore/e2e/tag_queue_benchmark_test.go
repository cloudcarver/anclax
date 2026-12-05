//go:build smoke

package taskcoree2e_test

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudcarver/anclax/pkg/taskcore/ctrl"
	"github.com/cloudcarver/anclax/pkg/taskcore/store"
	"github.com/cloudcarver/anclax/pkg/zcore/model"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
)

// Run with make benchmark-tag-queue. Compare the same tagged business task
// through the public producer API. Each observation includes its commit.
func TestTaskTagQueueEnqueueBenchmark(t *testing.T) {
	if os.Getenv("ANCLAX_QUEUE_BENCHMARK") != "1" {
		t.Skip("use make benchmark-tag-queue")
	}
	const n, capacity = 1024, 24576
	type scenario struct {
		name                      string
		producers, initial, limit int
		full                      bool
	}
	cases := []scenario{
		{"unlimited", 1, 0, -1, false}, {"limited", 1, 0, capacity, false},
		{"unlimited", 8, 0, -1, false}, {"limited", 8, 0, capacity, false},
		{"dense-unlimited", 8, capacity - n, -1, false}, {"dense-limited", 8, capacity - n, capacity, false},
		{"full", 8, capacity, capacity, true},
	}
	withSmokePostgres(t, func(ctx context.Context, m model.ModelInterface) {
		conn, err := pgx.Connect(ctx, smokePostgresDSN())
		require.NoError(t, err)
		defer conn.Close(ctx)
		s := store.NewTaskStore(m)
		control := ctrl.NewWorkerControlPlane(m, nil, s, nil)
		for round := 1; round <= 3; round++ {
			for _, c := range cases {
				require.NoError(t, resetDSTState(ctx, m))
				// Seed the identical live backlog in each pair, outside the measurement.
				_, err := conn.Exec(ctx, `INSERT INTO anclax.tasks(attributes,spec,status)
					SELECT '{"tags":["bench"],"priority":0,"weight":1}','{"type":"queue-probe","payload":{}}','pending'
					FROM generate_series(1,$1::int)`, c.initial)
				require.NoError(t, err)
				if c.limit >= 0 {
					require.NoError(t, control.SetTagQueueLimit(ctx, "bench", int32(c.limit)))
				}
				_, err = conn.Exec(ctx, "ANALYZE anclax.tasks; ANALYZE anclax.task_tag_queue_slots")
				require.NoError(t, err)
				// Warm each producer connection, including the actual reserve/release
				// path for capped queues, and restore the original depth.
				var wg sync.WaitGroup
				warm := make(chan error, c.producers)
				for range c.producers {
					wg.Go(func() {
						for range 8 {
							id, err := s.PushTask(ctx, queueTask("bench"))
							if c.full && errors.Is(err, store.ErrQueueFull) {
								continue
							}
							if err == nil {
								err = s.CancelTask(ctx, id)
							}
							if err != nil {
								warm <- err
								return
							}
						}
					})
				}
				wg.Wait()
				close(warm)
				for err := range warm {
					require.NoError(t, err)
				}
				if round == 1 && c.name == "dense-limited" {
					rows, err := conn.Query(ctx, `EXPLAIN (ANALYZE, BUFFERS, COSTS OFF) SELECT slot_no FROM anclax.task_tag_queue_slots
						WHERE tag='bench' AND task_id IS NULL AND NOT retired ORDER BY slot_no LIMIT 1 FOR NO KEY UPDATE SKIP LOCKED`)
					require.NoError(t, err)
					lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
					require.NoError(t, err)
					t.Logf("near-full slot lookup\n%s", strings.Join(lines, "\n"))
				}
				latency := make([]time.Duration, n)
				failures := make(chan error, c.producers)
				start := make(chan struct{})
				for producer := range c.producers {
					wg.Go(func() {
						<-start
						for i := producer; i < n; i += c.producers {
							task := queueTask("bench")
							at := time.Now()
							_, err := s.PushTask(ctx, task)
							latency[i] = time.Since(at)
							if c.full && errors.Is(err, store.ErrQueueFull) {
								continue
							}
							if c.full || err != nil {
								failures <- errors.Join(errors.New("unexpected enqueue result"), err)
								return
							}
						}
					})
				}
				at := time.Now()
				close(start)
				wg.Wait()
				elapsed := time.Since(at)
				close(failures)
				for err := range failures {
					require.NoError(t, err)
				}
				want := c.initial
				if !c.full {
					want += n
				}
				var pending int
				require.NoError(t, conn.QueryRow(ctx, "SELECT count(*) FROM anclax.tasks WHERE status='pending'").Scan(&pending))
				require.Equal(t, want, pending)
				if c.limit >= 0 {
					state, err := control.GetTagQueueUsage(ctx, "bench")
					require.NoError(t, err)
					require.Equal(t, int32(want), state.InUse)
				}
				slices.Sort(latency)
				t.Logf("round=%d mode=%s producers=%d initial=%d limit=%d n=%d ops/s=%.0f p50_us=%d p95_us=%d p99_us=%d", round, c.name, c.producers, c.initial, c.limit, n, float64(n)/elapsed.Seconds(), latency[(n*50-1)/100].Microseconds(), latency[(n*95-1)/100].Microseconds(), latency[(n*99-1)/100].Microseconds())
			}
			slices.Reverse(cases)
		}
	})
}
