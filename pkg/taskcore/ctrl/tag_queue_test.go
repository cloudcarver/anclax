package ctrl

import (
	"context"
	"errors"
	"testing"

	"github.com/cloudcarver/anclax/pkg/utils"
	"github.com/cloudcarver/anclax/pkg/zcore/model"
	"github.com/cloudcarver/anclax/pkg/zgen/querier"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

func TestTagQueueControl(t *testing.T) {
	ctx := context.Background()
	m := model.NewMockModelInterface(gomock.NewController(t))
	s := NewWorkerControlPlane(m, nil, nil, nil)
	require.Error(t, s.SetTagQueueLimit(ctx, "", 1))
	require.Error(t, s.SetTagQueueLimit(ctx, "q", -1))
	require.Error(t, s.RemoveTagQueueLimit(ctx, ""))
	_, err := s.GetTagQueueUsage(ctx, "")
	require.Error(t, err)
	for _, n := range []int32{-1, 0, 1001} {
		_, err := s.ListTagQueueLimits(ctx, "", n)
		require.Error(t, err)
	}

	dbErr := errors.New("connection lost")
	for _, dbResult := range []error{nil, dbErr} {
		m.EXPECT().SetTaskTagQueueLimit(ctx, querier.SetTaskTagQueueLimitParams{Tag: "q", MaxOutstanding: 0}).Return(dbResult)
		require.ErrorIs(t, s.SetTagQueueLimit(ctx, "q", 0), dbResult)
		m.EXPECT().RemoveTaskTagQueueLimit(ctx, "q").Return(dbResult)
		require.ErrorIs(t, s.RemoveTagQueueLimit(ctx, "q"), dbResult)
	}
	m.EXPECT().GetTaskTagQueueUsage(ctx, "q").Return(nil, pgx.ErrNoRows)
	state, err := s.GetTagQueueUsage(ctx, "q")
	require.NoError(t, err)
	require.Equal(t, &TagQueueUsage{Tag: "q"}, state)
	m.EXPECT().GetTaskTagQueueUsage(ctx, "q").Return(nil, dbErr)
	_, err = s.GetTagQueueUsage(ctx, "q")
	require.ErrorIs(t, err, dbErr)
	row := &querier.AnclaxTaskTagQueueUsage{Tag: "q", MaxOutstanding: 1, InUse: 3}
	m.EXPECT().GetTaskTagQueueUsage(ctx, "q").Return(row, nil)
	state, err = s.GetTagQueueUsage(ctx, "q")
	require.NoError(t, err)
	require.Equal(t, &TagQueueUsage{Tag: "q", MaxOutstanding: utils.Ptr(int32(1)), InUse: 3}, state)
	first := querier.ListTaskTagQueueLimitsParams{PageSize: 1000}
	m.EXPECT().ListTaskTagQueueLimits(ctx, first).Return([]*querier.AnclaxTaskTagQueueUsage{row, {Tag: "z", MaxOutstanding: 0}}, nil)
	rows, err := s.ListTagQueueLimits(ctx, "", 1000)
	require.NoError(t, err)
	require.Equal(t, []TagQueueUsage{*state, {Tag: "z", MaxOutstanding: utils.Ptr(int32(0))}}, rows)
	last := querier.ListTaskTagQueueLimitsParams{AfterTag: "z", PageSize: 1}
	m.EXPECT().ListTaskTagQueueLimits(ctx, last).Return(nil, nil)
	rows, err = s.ListTagQueueLimits(ctx, "z", 1)
	require.NoError(t, err)
	require.Equal(t, []TagQueueUsage{}, rows)
	m.EXPECT().ListTaskTagQueueLimits(ctx, last).Return(nil, dbErr)
	_, err = s.ListTagQueueLimits(ctx, "z", 1)
	require.ErrorIs(t, err, dbErr)
}
