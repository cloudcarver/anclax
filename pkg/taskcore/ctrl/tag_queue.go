package ctrl

import (
	"context"
	"errors"
	"fmt"

	"github.com/cloudcarver/anclax/pkg/zgen/querier"
	"github.com/jackc/pgx/v5"
)

// TagQueueUsage describes outstanding business tasks, including paused tasks
// and terminal tasks awaiting lease cleanup. A nil limit means unlimited.
type TagQueueUsage struct {
	Tag            string
	MaxOutstanding *int32
	InUse          int32
}

// SetTagQueueLimit applies to existing and future tasks. Zero closes admission.
// Existing owners survive a reduced limit and can always finish.
func (s *WorkerControlPlane) SetTagQueueLimit(ctx context.Context, tag string, maxOutstanding int32) error {
	if tag == "" {
		return errors.New("tag cannot be empty")
	}
	if maxOutstanding < 0 {
		return errors.New("tag queue limit must be non-negative")
	}
	if err := s.model.SetTaskTagQueueLimit(ctx, querier.SetTaskTagQueueLimitParams{Tag: tag, MaxOutstanding: maxOutstanding}); err != nil {
		return fmt.Errorf("set tag queue limit: %w", err)
	}
	return nil
}

// RemoveTagQueueLimit restores unlimited enqueue for the tag.
func (s *WorkerControlPlane) RemoveTagQueueLimit(ctx context.Context, tag string) error {
	if tag == "" {
		return errors.New("tag cannot be empty")
	}
	if err := s.model.RemoveTaskTagQueueLimit(ctx, tag); err != nil {
		return fmt.Errorf("remove tag queue limit: %w", err)
	}
	return nil
}

// GetTagQueueUsage returns the configured capacity and current slot ownership.
func (s *WorkerControlPlane) GetTagQueueUsage(ctx context.Context, tag string) (*TagQueueUsage, error) {
	if tag == "" {
		return nil, errors.New("tag cannot be empty")
	}
	row, err := s.model.GetTaskTagQueueUsage(ctx, tag)
	if errors.Is(err, pgx.ErrNoRows) {
		return &TagQueueUsage{Tag: tag}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get tag queue usage: %w", err)
	}
	return &TagQueueUsage{Tag: row.Tag, MaxOutstanding: &row.MaxOutstanding, InUse: row.InUse}, nil
}

// ListTagQueueLimits returns configured tags in order, starting after afterTag.
func (s *WorkerControlPlane) ListTagQueueLimits(ctx context.Context, afterTag string, pageSize int32) ([]TagQueueUsage, error) {
	if pageSize < 1 || pageSize > 1000 {
		return nil, errors.New("page size must be between 1 and 1000")
	}
	rows, err := s.model.ListTaskTagQueueLimits(ctx, querier.ListTaskTagQueueLimitsParams{AfterTag: afterTag, PageSize: pageSize})
	if err != nil {
		return nil, fmt.Errorf("list tag queue limits: %w", err)
	}
	result := make([]TagQueueUsage, 0, len(rows))
	for _, row := range rows {
		result = append(result, TagQueueUsage{Tag: row.Tag, MaxOutstanding: &row.MaxOutstanding, InUse: row.InUse})
	}
	return result, nil
}
