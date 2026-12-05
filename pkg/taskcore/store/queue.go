package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/cloudcarver/anclax/pkg/zgen/querier"
)

// ErrQueueFull signals that a tag has reached its outstanding task limit.
var ErrQueueFull = errors.New("task tag queue full")

// QueueFullError identifies the tag that rejected a new task. A caller using
// PushTaskWithTx may handle this result and keep using the same transaction.
type QueueFullError struct {
	Tag string
}

func (e *QueueFullError) Error() string { return fmt.Sprintf("%s: %q", ErrQueueFull, e.Tag) }
func (e *QueueFullError) Unwrap() error { return ErrQueueFull }

func insertTask(ctx context.Context, q querier.Querier, p querier.CreateTaskParams) (int32, error) {
	if p.Attributes.Tags == nil || len(*p.Attributes.Tags) == 0 {
		row, err := q.CreateTask(ctx, p)
		if err != nil {
			return 0, err
		}
		return row.ID, nil
	}
	attrs, err := json.Marshal(p.Attributes)
	if err != nil {
		return 0, err
	}
	spec, err := json.Marshal(p.Spec)
	if err != nil {
		return 0, err
	}
	row, err := q.EnqueueTaggedTask(ctx, querier.EnqueueTaggedTaskParams{
		Attributes: attrs, Spec: spec, Status: p.Status, StartedAt: p.StartedAt,
		UniqueTag: p.UniqueTag, ParentTaskID: p.ParentTaskID, SerialKey: p.SerialKey,
		SerialID: p.SerialID, Priority: p.Priority, Weight: p.Weight,
	})
	if err != nil {
		return 0, err
	}
	if row.FullTag != "" {
		return 0, &QueueFullError{Tag: row.FullTag}
	}
	return row.ID, nil
}
