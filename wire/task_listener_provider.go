package wire

import (
	"fmt"

	"github.com/cloudcarver/anclax/pkg/app/closer"
	"github.com/cloudcarver/anclax/pkg/config"
	tasklistener "github.com/cloudcarver/anclax/pkg/taskcore/listener"
	"github.com/cloudcarver/anclax/pkg/zcore/model"
)

func NewConfiguredTaskEventListener(cfg *config.Config, m model.ModelInterface, cm *closer.CloserManager) (tasklistener.TaskEventListener, error) {
	if cfg.TaskListener.PollInterval == nil {
		return NewTaskEventListener(m, cm), nil
	}
	l, err := tasklistener.NewPollingTaskEventListenerWithInterval(m, *cfg.TaskListener.PollInterval)
	if err != nil {
		return nil, fmt.Errorf("taskListener.pollInterval: %w", err)
	}
	cm.Register(l.Close)
	return l, nil
}

func NewTaskEventListener(m model.ModelInterface, cm *closer.CloserManager) tasklistener.TaskEventListener {
	l := tasklistener.NewPollingTaskEventListener(m)
	cm.Register(l.Close)
	return l
}
