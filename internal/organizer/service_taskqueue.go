package organizer

import (
	"context"
	"fmt"

	"github.com/Qoo-330ml/Hexgate/internal/hexlog"
)

func (s *Service) RunTaskAsync(index int) error {
	return s.runAsync(index, func(ctx context.Context) (RunResult, error) {
		return s.RunTaskWithResultAndHint(ctx, index, nil)
	})
}

func (s *Service) runAsync(index int, run func(context.Context) (RunResult, error)) error {
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return fmt.Errorf("已有识别整理任务正在运行")
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.running = true
	s.taskIndex = index
	s.cancel = cancel
	s.mu.Unlock()

	go func() {
		resetRunning := func() func(index int, result RunResult) {
			s.mu.Lock()
			defer s.mu.Unlock()
			afterRun := s.afterRun
			s.running = false
			s.taskIndex = -1
			s.cancel = nil
			return afterRun
		}
		completed := false
		defer func() {
			if !completed {
				resetRunning()
			}
		}()
		result, err := run(ctx)
		if err != nil {
			s.emitEvent(ctx, hexlog.New("error", "organizer", "organizer.task_failed").
				Narrative("识别整理任务 #%d 执行异常中止", index).
				Group("任务", hexlog.Mono("任务索引", fmt.Sprintf("#%d", index))).
				Error(err))
			return
		}
		afterRun := resetRunning()
		completed = true
		if afterRun != nil {
			afterRun(index, result)
		}
	}()
	return nil
}

func (s *Service) RunTaskBlocking(ctx context.Context, index int) error {
	_, err := s.RunTaskBlockingWithResult(ctx, index)
	return err
}

func (s *Service) RunTaskBlockingWithResult(ctx context.Context, index int) (RunResult, error) {
	return s.RunTaskBlockingWithResultAndHint(ctx, index, nil)
}

func (s *Service) RunTaskBlockingWithResultAndHint(ctx context.Context, index int, hint *MediaHint) (RunResult, error) {
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return RunResult{}, fmt.Errorf("已有识别整理任务正在运行")
	}
	ctx, cancel := context.WithCancel(ctx)
	s.running = true
	s.taskIndex = index
	s.cancel = cancel
	s.mu.Unlock()

	defer func() {
		cancel()
		s.mu.Lock()
		s.running = false
		s.taskIndex = -1
		s.cancel = nil
		s.mu.Unlock()
	}()

	return s.RunTaskWithResultAndHint(ctx, index, hint)
}

func (s *Service) Cancel() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.running || s.cancel == nil {
		return false
	}
	s.cancel()
	return true
}

func (s *Service) RunTask(ctx context.Context, index int) error {
	_, err := s.RunTaskWithResultAndHint(ctx, index, nil)
	return err
}

func (s *Service) RunTaskWithResult(ctx context.Context, index int) (RunResult, error) {
	return s.RunTaskWithResultAndHint(ctx, index, nil)
}

func (s *Service) hydrateMediaHint(hint *MediaHint) (*MediaHint, error) {
	if hint == nil || hint.PipelineJobID == 0 {
		return hint, nil
	}
	if s.store == nil {
		return nil, newMediaContextError(MediaErrorContextInvalid, "媒体流水线任务 %d 无法从数据库加载", hint.PipelineJobID)
	}
	job, err := s.store.GetMediaPipelineJob(hint.PipelineJobID)
	if err != nil {
		return nil, fmt.Errorf("加载媒体流水线任务 %d 失败: %w", hint.PipelineJobID, err)
	}
	loaded := &MediaHint{
		PipelineJobID:     job.ID,
		SnapshotID:        job.SnapshotID,
		OverwriteExisting: job.OverwriteExisting,
		Context: MediaContext{
			Version:            1,
			Mode:               MediaIdentityMode(job.IdentityMode),
			Origin:             MediaOrigin(job.Origin),
			CorrelationID:      job.CorrelationID,
			SubscriptionID:     job.SubscriptionID,
			MediaRequestID:     job.MediaRequestID,
			MediaType:          normalizedMediaType(job.MediaType),
			TMDBID:             job.TMDBID,
			CanonicalTitle:     job.CanonicalTitle,
			OriginalTitle:      job.OriginalTitle,
			Year:               job.MediaYear,
			SeasonNumber:       job.SeasonNumber,
			StartEpisodeNumber: job.StartEpisodeNumber,
			TotalEpisodeCount:  job.TotalEpisodeCount,
		},
	}
	if err := loaded.Context.Validate(); err != nil {
		return nil, err
	}
	return loaded, nil
}
