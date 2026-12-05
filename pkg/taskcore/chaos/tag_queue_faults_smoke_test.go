//go:build smoke

package chaos

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/cloudcarver/anclax/pkg/zgen/querier"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
)

const (
	chaosBacklogTag   = "chaos:queue:backlog"
	chaosBacklogLimit = 1
)

// Compare physical owners to the live task rows in a single database snapshot.
func checkChaosBacklog(ctx context.Context, h *Harness) (int, error) {
	var inUse, mismatches int
	err := h.inspector.pool.QueryRow(ctx, `WITH expected AS (
		SELECT id FROM anclax.tasks WHERE (attributes->'tags') ? $1
		AND (status IN ('pending','ready','running','paused') OR locked_at IS NOT NULL)
	), owners AS (
		SELECT task_id AS id FROM anclax.task_tag_queue_slots WHERE tag=$1 AND task_id IS NOT NULL
	)
	SELECT count(owners.id), count(*) FILTER (WHERE expected.id IS NULL OR owners.id IS NULL)
	FROM expected FULL JOIN owners USING (id)`, chaosBacklogTag).Scan(&inUse, &mismatches)
	if err != nil {
		return 0, err
	}
	if mismatches != 0 || inUse > chaosBacklogLimit {
		return 0, fmt.Errorf("queue %s: %d owners differ from live tasks, %d slots in use, limit %d", chaosBacklogTag, mismatches, inUse, chaosBacklogLimit)
	}
	return inUse, nil
}

// Interrupt both kinds of owners: an uncommitted producer must release its
// slot, while a committed task must keep it across worker and database loss.
func runTagQueueFaultScenarios(t *testing.T, h *Harness) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	const tag = "chaos:queue:one"
	pool := h.inspector.pool
	q := querier.New(pool)
	require.NoError(t, q.SetTaskTagQueueLimit(ctx, querier.SetTaskTagQueueLimitParams{Tag: tag, MaxOutstanding: 1}))
	user := h.User()
	request := func(name string) SubmitStressProbeRequest {
		return SubmitStressProbeRequest{
			TaskName: "QUEUE-" + name, UniqueTag: "QUEUE-" + name,
			Group: "chaos:gate:queue:" + name, Labels: []string{"queue-fault"}, Tags: []string{tag},
		}
	}
	owner, next := request("owner"), request("next")
	defer h.gateService.release(owner.Group)
	defer h.gateService.release(next.Group)

	acquired, err := pool.Acquire(ctx)
	require.NoError(t, err)
	producer := acquired.Hijack()
	defer producer.Close(context.Background())
	tx, err := producer.Begin(ctx)
	require.NoError(t, err)
	var abandoned int32
	err = tx.QueryRow(ctx, `INSERT INTO anclax.tasks(attributes,spec,status)
		VALUES (jsonb_build_object('tags',ARRAY[$1::text]),'{"type":"abandoned","payload":{}}','pending') RETURNING id`, tag).Scan(&abandoned)
	require.NoError(t, err)
	type submission struct {
		id  int32
		err error
	}
	result := make(chan submission, 1)
	go func() {
		id, err := user.SubmitStressProbe(ctx, owner)
		result <- submission{id, err}
	}()
	pid := int32(producer.PgConn().PID())
	require.Eventually(t, func() bool {
		var waiting bool
		err := pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE $1::int=ANY(pg_blocking_pids(pid)))", pid).Scan(&waiting)
		return err == nil && waiting
	}, 5*time.Second, 20*time.Millisecond)
	var killed bool
	require.NoError(t, pool.QueryRow(ctx, "SELECT pg_terminate_backend($1)", pid).Scan(&killed))
	require.True(t, killed)
	got := <-result
	require.NoError(t, got.err)
	_, err = q.GetTaskByID(ctx, abandoned)
	require.ErrorIs(t, err, pgx.ErrNoRows)

	assertOwner := func() {
		t.Helper()
		var id int32
		require.NoError(t, pool.QueryRow(ctx, "SELECT task_id FROM anclax.task_tag_queue_slots WHERE tag=$1", tag).Scan(&id))
		require.Equal(t, got.id, id)
		dup, err := user.SubmitStressProbe(ctx, owner)
		require.NoError(t, err)
		require.Equal(t, got.id, dup)
		_, err = user.SubmitStressProbe(ctx, next)
		require.ErrorContains(t, err, "task tag queue full")
	}
	start := func(name string) {
		t.Helper()
		require.NoError(t, h.StartWorker(ctx, name, []string{"queue-fault"}))
		t.Cleanup(func() { _ = h.StopWorker(context.Background(), name, true) })
		require.NoError(t, h.WaitWorkerOnline(ctx, name, true, 10*time.Second))
	}
	waitGate := func(req SubmitStressProbeRequest, attempts int) {
		t.Helper()
		require.Eventually(t, func() bool { return len(h.gateService.snapshot(req.Group)) == attempts }, 12*time.Second, 20*time.Millisecond)
	}
	start("queue-owner")
	waitGate(owner, 1)
	assertOwner()
	old, err := q.GetTaskByID(ctx, got.id)
	require.NoError(t, err)
	require.NoError(t, h.StopWorker(ctx, "queue-owner", true))
	require.NoError(t, h.StopControlPlane(ctx))
	require.NoError(t, h.RestartPostgres(ctx))
	require.NoError(t, h.StartControlPlane(ctx))
	assertOwner()
	start("queue-replacement")
	waitGate(owner, 2)
	assertOwner()
	_, err = q.FinalizeTaskAttempt(ctx, querier.FinalizeTaskAttemptParams{ID: old.ID, WorkerID: old.WorkerID, LeaseVersion: old.LeaseVersion, Status: "completed"})
	require.ErrorIs(t, err, pgx.ErrNoRows)
	assertOwner()
	h.gateService.release(owner.Group)
	status, err := user.WaitForTask(ctx, got.id, 10*time.Second)
	require.NoError(t, err)
	require.Equal(t, "completed", status)
	nextID, err := user.SubmitStressProbe(ctx, next)
	require.NoError(t, err)
	require.NotEqual(t, got.id, nextID)
	waitGate(next, 1)
	h.gateService.release(next.Group)
	status, err = user.WaitForTask(ctx, nextID, 10*time.Second)
	require.NoError(t, err)
	require.Equal(t, "completed", status)
	usage, err := q.GetTaskTagQueueUsage(ctx, tag)
	require.NoError(t, err)
	require.Zero(t, usage.InUse)
	h.report.AddEvent("assert.tag_queue_recovery", tag, "producer disconnect released its uncommitted slot and the committed slot survived worker takeover", map[string]any{"aborted": abandoned, "owner": got.id, "next": nextID})
}
