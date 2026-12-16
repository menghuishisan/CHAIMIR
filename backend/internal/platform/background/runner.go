// Package background 管理模块周期任务和执行期间续租的生命周期。
package background

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"
	"uuid"

	"chaimir/internal/contracts/apperr"
	"chaimir/pkg/logging"
)

// Task 描述一个可按固定间隔运行的后台任务。
type Task struct {
	Name     string
	Interval time.Duration
	Run      func(context.Context) error
}

// Start 校验整组任务后启动；调用方先取消 ctx，再等待全部回调退出。
func Start(ctx context.Context, tasks ...Task) (wait func(), err error) {
	if ctx == nil {
		return nil, fmt.Errorf("后台任务缺少 context")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for _, task := range tasks {
		if task.Name == "" || task.Run == nil || task.Interval <= 0 {
			return nil, fmt.Errorf("后台任务 %q 缺少名称、回调或有效间隔", task.Name)
		}
	}
	var running sync.WaitGroup
	for _, task := range tasks {
		running.Go(func() { run(ctx, task) })
	}
	return running.Wait, nil
}

// WithRenewal 统一首次确认、执行和续租；租约时长至少 1 秒。
// started 区分未获得执行权和已运行的回调；leaseLost 只标记执行期间丢租。
// 所有确认窗口从请求开始计算，迟到成功不能启动或延长工作。
// 执行退出时取消并等待续租结束，保留原始错误链及异常传播。
func WithRenewal(ctx context.Context, leaseDuration time.Duration, renew func(context.Context) (bool, error), run func(context.Context) error) (started, leaseLost bool, resultErr error) {
	if ctx == nil || renew == nil || run == nil || leaseDuration < time.Second {
		return false, false, fmt.Errorf("续租执行缺少上下文、回调或有效租约时长")
	}
	startedAt := time.Now()
	renewed, err := confirm(ctx, startedAt.Add(leaseDuration), nil, renew)
	if err != nil || !renewed {
		return false, false, err
	}
	schedule := renewalSchedule{ttl: leaseDuration, interval: min(leaseDuration/3, 30*time.Second)}
	workErr, renewalErr := schedule.run(ctx, ctx, startedAt, renew, run)
	if renewalErr != nil {
		return true, true, errors.Join(renewalErr, workErr)
	}
	if workErr == nil {
		workErr = ctx.Err()
	}
	return true, false, workErr
}

// WithObtainedLease 保护已经取得的互斥租约。父请求取消后仍为清理续租，释放由持有者负责。
func WithObtainedLease(ctx context.Context, startedAt time.Time, ttl time.Duration, refresh func(context.Context) error, run func(context.Context) error) error {
	if ctx == nil || refresh == nil || run == nil || ttl < 3*time.Millisecond {
		return fmt.Errorf("执行租约参数不完整")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !time.Now().Before(startedAt.Add(ttl)) {
		return context.DeadlineExceeded
	}
	schedule := renewalSchedule{ttl: ttl, requestLimit: ttl / 3}
	workErr, renewalErr := schedule.run(ctx, context.WithoutCancel(ctx), startedAt, func(ctx context.Context) (bool, error) {
		err := refresh(ctx)
		return err == nil, err
	}, run)
	if renewalErr != nil {
		return errors.Join(workErr, fmt.Errorf("执行租约续期失败: %w", renewalErr))
	}
	return workErr
}

// confirm 在到期时直接取消工作，驱动退出或清理可能晚于这一时刻。
func confirm(ctx context.Context, until time.Time, cancelWork context.CancelCauseFunc, renew func(context.Context) (bool, error)) (bool, error) {
	call, cancel := context.WithDeadline(ctx, until)
	defer cancel()
	if err := call.Err(); err != nil {
		return false, err
	}
	if cancelWork != nil {
		stop := context.AfterFunc(call, func() {
			if call.Err() == context.DeadlineExceeded {
				cancelWork(context.DeadlineExceeded)
			}
		})
		defer stop()
	}
	ok, err := renew(call)
	// 工作结束先取消续租时，丢弃随后到达的结果。超时先发生则保留驱动错误。
	switch call.Err() {
	case context.Canceled:
		if cancelWork != nil {
			return false, context.Canceled
		}
		if err == nil {
			err = context.Canceled
		}
	case context.DeadlineExceeded:
		if !errors.Is(err, context.DeadlineExceeded) {
			err = errors.Join(context.DeadlineExceeded, err)
		}
	default:
		if !time.Now().Before(until) {
			err = errors.Join(context.DeadlineExceeded, err)
		}
	}
	return ok, err
}

type renewalSchedule struct {
	ttl          time.Duration
	interval     time.Duration // 零表示按剩余租期的三分之一调度。
	requestLimit time.Duration // 零表示只受当前租期约束。
}

func (s renewalSchedule) run(ctx, parent context.Context, start time.Time, renew func(context.Context) (bool, error), run func(context.Context) error) (workErr, renewalErr error) {
	work, cancelWork := context.WithCancelCause(ctx)
	heartbeat, stop := context.WithCancel(parent)
	var running sync.WaitGroup
	running.Go(func() {
		delay := func() time.Duration {
			if s.interval > 0 {
				return time.Until(start.Add(s.interval))
			}
			return time.Until(start.Add(s.ttl)) / 3
		}
		timer := time.NewTimer(delay())
		defer timer.Stop()
		for {
			select {
			case <-heartbeat.Done():
				return
			case <-timer.C:
			}
			requestedAt := time.Now()
			until := start.Add(s.ttl)
			if s.requestLimit > 0 && requestedAt.Add(s.requestLimit).Before(until) {
				until = requestedAt.Add(s.requestLimit)
			}
			ok, err := confirm(heartbeat, until, cancelWork, renew)
			if parent.Err() != nil || (heartbeat.Err() != nil && err == context.Canceled) {
				return
			}
			if err != nil || !ok {
				if err == nil {
					err = fmt.Errorf("租约已过期或被其他 worker 接管")
				}
				renewalErr = err
				cancelWork(err)
				return
			}
			start = requestedAt
			timer.Reset(delay())
		}
	})
	defer func() {
		stop()
		running.Wait()
		cancelWork(nil)
	}()
	workErr = run(work)
	return
}

func run(ctx context.Context, task Task) {
	ticker := time.NewTicker(task.Interval)
	defer ticker.Stop()

	for ctx.Err() == nil {
		runOnce(ctx, task)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func runOnce(ctx context.Context, task Task) {
	traceID := uuid.New().String()
	ctx = logging.WithTrace(ctx, traceID)
	ctx = logging.WithAttrs(ctx,
		slog.Int64("tenant_id", 0),
		slog.String("task", task.Name),
		slog.String("operation_scope", "system_background"),
	)
	defer func() {
		if v := recover(); v != nil {
			logging.ErrorContext(ctx, "background task panic", fmt.Errorf("%v\n%s", v, debug.Stack()))
		}
	}()
	if err := task.Run(ctx); err != nil {
		logging.ErrorContext(ctx, "background task failed", apperr.AsAppError(err))
	}
}
