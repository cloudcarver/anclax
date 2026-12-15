package wire

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cloudcarver/anclax/pkg/app/closer"
	"github.com/cloudcarver/anclax/pkg/config"
	"github.com/cloudcarver/anclax/pkg/taskcore/ctrl"
	"github.com/cloudcarver/anclax/pkg/zcore/model"
	"github.com/cloudcarver/anclax/pkg/zgen/querier"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	"gopkg.in/yaml.v3"
)

func TestWaitForTaskPollInterval(t *testing.T) {
	for _, tc := range []struct {
		name string
		yaml string
		want time.Duration
	}{
		{"default", "worker: {pollinterval: 10ms}", time.Second},
		{"custom", "worker: {pollinterval: 10ms}\ntaskListener: {pollInterval: 50ms}", 50 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var cfg config.Config
				require.NoError(t, yaml.Unmarshal([]byte(tc.yaml), &cfg))
				m := model.NewMockModelInterface(gomock.NewController(t))
				m.EXPECT().ListTaskWaitStatuses(gomock.Any(), []int32{42}).Return(
					[]*querier.ListTaskWaitStatusesRow{{ID: 42, Status: "completed"}}, nil)
				cm := closer.NewCloserManager()
				defer cm.Close()
				listener, err := NewConfiguredTaskEventListener(&cfg, m, cm)
				require.NoError(t, err)
				cp := ctrl.NewWorkerControlPlane(m, nil, nil, listener)
				ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
				defer cancel()
				start := time.Now()
				require.NoError(t, cp.WaitForTask(ctx, 42))
				require.Equal(t, tc.want, time.Since(start))
			})
		})
	}
}

func TestTaskListenerRejectsNonPositivePollInterval(t *testing.T) {
	for _, interval := range []time.Duration{0, -time.Second} {
		cfg := &config.Config{TaskListener: config.TaskListener{PollInterval: &interval}}
		cm := closer.NewCloserManager()
		listener, err := NewConfiguredTaskEventListener(cfg, nil, cm)
		require.ErrorContains(t, err, "taskListener.pollInterval")
		require.Nil(t, listener)
	}
}
