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

	"chaimir/pkg/apperr"
	"chaimir/pkg/logging"

	"github.com/google/uuid"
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
	confirm := func(ctx context.Context, until time.Time) (bool, error) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if !time.Now().Before(until) {
			return false, context.DeadlineExceeded
		}
		callCtx, cancel := context.WithDeadline(ctx, until)
		defer cancel()
		renewed, err := renew(callCtx)
		if err == nil {
			err = callCtx.Err()
		}
		if err == nil && !time.Now().Before(until) {
			err = context.DeadlineExceeded
		}
		return renewed, err
	}
	confirmedAt := time.Now()
	leaseUntil := confirmedAt.Add(leaseDuration)
	renewed, err := confirm(ctx, leaseUntil)
	if err != nil || !renewed {
		return false, false, err
	}
	workCtx, cancelWork := context.WithCancel(ctx)
	renewCtx, cancelRenew := context.WithCancel(ctx)
	stop := make(chan struct{})
	done := make(chan struct{})
	var renewalErr error
	go func() {
		defer close(done)
		interval := min(leaseDuration/3, 30*time.Second)
		timer := time.NewTimer(max(time.Until(confirmedAt.Add(interval)), 0))
		defer timer.Stop()
		for {
			select {
			case <-renewCtx.Done():
				return
			case <-timer.C:
				if renewCtx.Err() != nil {
					return
				}
				requestedAt := time.Now()
				renewed, err := confirm(renewCtx, leaseUntil)
				select {
				case <-stop:
					return
				case <-ctx.Done():
					return
				default:
				}
				if err == nil && renewed {
					leaseUntil = requestedAt.Add(leaseDuration)
					timer.Reset(max(time.Until(requestedAt.Add(interval)), 0))
					continue
				}
				if err == nil {
					err = fmt.Errorf("租约已过期或被其他 worker 接管")
				}
				renewalErr = err
				cancelWork()
				return
			}
		}
	}()
	defer func() {
		close(stop)
		cancelRenew()
		<-done
		cancelWork()
		leaseLost = renewalErr != nil
		if leaseLost {
			resultErr = errors.Join(renewalErr, resultErr)
		} else if resultErr == nil {
			resultErr = ctx.Err()
		}
	}()
	return true, false, run(workCtx)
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
	traceID := uuid.NewString()
	ctx = logging.WithTrace(ctx, traceID)
	ctx = logging.WithAttrs(ctx,
		slog.Int64("tenant_id", 0),
		slog.String("task", task.Name),
		slog.String("operation_scope", "system_background"),
	)
	defer func() {
		if v := recover(); v != nil {
			logging.ErrorContext(ctx, "background task panic", fmt.Sprintf("%v\n%s", v, debug.Stack()))
		}
	}()
	if err := task.Run(ctx); err != nil {
		logging.ErrorContext(ctx, "background task failed", apperr.AsAppError(err).LogString())
	}
}
