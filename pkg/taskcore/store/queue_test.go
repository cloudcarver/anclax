package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/cloudcarver/anclax/pkg/utils"
	"github.com/cloudcarver/anclax/pkg/zcore/model"
	"github.com/cloudcarver/anclax/pkg/zgen/apigen"
	"github.com/cloudcarver/anclax/pkg/zgen/querier"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

func TestQueueAdmissionProducer(t *testing.T) {
	ctx := context.Background()
	m := model.NewMockModelInterface(gomock.NewController(t))
	store := NewTaskStore(m)
	tags := []string{"a", "b"}
	task := apigen.Task{Status: apigen.Pending, Spec: apigen.TaskSpec{Type: "job", Payload: json.RawMessage(`{"n":1}`)}, Attributes: apigen.TaskAttributes{Tags: &tags}}
	t.Run("typed rejection and caller transaction", func(t *testing.T) {
		txModel := model.NewMockModelInterface(gomock.NewController(t))
		m.EXPECT().SpawnWithTx(nil).Return(txModel)
		txModel.EXPECT().EnqueueTaggedTask(ctx, gomock.Any()).Return(&querier.EnqueueTaggedTaskRow{FullTag: "b"}, nil)
		id, err := store.PushTaskWithTx(ctx, nil, &task)
		require.Zero(t, id)
		var full *QueueFullError
		require.ErrorIs(t, err, ErrQueueFull)
		require.ErrorAs(t, err, &full)
		require.Equal(t, "b", full.Tag)
		require.Contains(t, err.Error(), full.Tag)
	})
	t.Run("preserve scheduling and payload", func(t *testing.T) {
		p := task
		p.StartedAt = utils.Ptr(time.Now())
		p.ParentTaskId = utils.Ptr(int32(8))
		p.Attributes.SerialKey = utils.Ptr("chain")
		p.Attributes.SerialID = utils.Ptr(int32(0))
		p.Attributes.Weight = utils.Ptr(int32(3))
		p.Attributes.Priority = utils.Ptr(int32(5))
		m.EXPECT().EnqueueTaggedTask(ctx, gomock.Any()).DoAndReturn(func(_ context.Context, v querier.EnqueueTaggedTaskParams) (*querier.EnqueueTaggedTaskRow, error) {
			require.Equal(t, p.StartedAt, v.StartedAt)
			require.Equal(t, p.ParentTaskId, v.ParentTaskID)
			require.Equal(t, p.Attributes.SerialKey, v.SerialKey)
			require.Equal(t, p.Attributes.SerialID, v.SerialID)
			require.Equal(t, int32(3), v.Weight)
			require.Equal(t, int32(5), v.Priority)
			require.Equal(t, "pending", v.Status)
			require.JSONEq(t, `{"tags":["a","b"],"serialKey":"chain","serialID":0,"weight":3,"priority":5}`, string(v.Attributes))
			require.JSONEq(t, `{"type":"job","payload":{"n":1}}`, string(v.Spec))
			return &querier.EnqueueTaggedTaskRow{ID: 12}, nil
		})
		id, err := store.PushTask(ctx, &p)
		require.NoError(t, err)
		require.Equal(t, int32(12), id)
	})
	t.Run("conflict lookup before admission and retry only released unique tags", func(t *testing.T) {
		p := task
		p.UniqueTag = utils.Ptr("once")
		m.EXPECT().GetTaskByUniqueTag(ctx, p.UniqueTag).Return(&querier.AnclaxTask{ID: 9}, nil)
		id, err := store.PushTask(ctx, &p)
		require.NoError(t, err)
		require.Equal(t, int32(9), id)
		gomock.InOrder(
			m.EXPECT().GetTaskByUniqueTag(ctx, p.UniqueTag).Return(nil, pgx.ErrNoRows),
			m.EXPECT().EnqueueTaggedTask(ctx, gomock.Any()).Return(nil, pgx.ErrNoRows),
			m.EXPECT().GetTaskByUniqueTag(ctx, p.UniqueTag).Return(nil, pgx.ErrNoRows),
			m.EXPECT().EnqueueTaggedTask(ctx, gomock.Any()).Return(&querier.EnqueueTaggedTaskRow{FullTag: "a"}, nil),
		)
		id, err = store.PushTask(ctx, &p)
		require.Zero(t, id)
		require.ErrorIs(t, err, ErrQueueFull)
	})
	t.Run("propagate errors without retry", func(t *testing.T) {
		for _, cause := range []error{context.Canceled, context.DeadlineExceeded, errors.New("connection lost"), pgx.ErrNoRows} {
			m.EXPECT().EnqueueTaggedTask(ctx, gomock.Any()).Return(nil, cause)
			_, err := store.PushTask(ctx, &task)
			require.ErrorIs(t, err, cause)
			require.NotErrorIs(t, err, ErrQueueFull)
		}
		bad := task
		bad.Spec.Payload = []byte("{")
		_, err := store.PushTask(ctx, &bad)
		require.Error(t, err)
		require.NotErrorIs(t, err, ErrQueueFull)
	})
	t.Run("untagged insert", func(t *testing.T) {
		for _, tags := range []*[]string{nil, utils.Ptr([]string{})} {
			p := task
			p.Attributes.Tags = tags
			m.EXPECT().CreateTask(ctx, gomock.Any()).Return(&querier.AnclaxTask{ID: 3}, nil)
			id, err := store.PushTask(ctx, &p)
			require.NoError(t, err)
			require.Equal(t, int32(3), id)
		}
	})
}
