// grade events 文件负责订阅教学成绩更新事件并驱动 M11 聚合重算。
package grade

import (
	"context"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/eventbus"
)

// SubscribeEvents 注册 M11 事件订阅。
func SubscribeEvents(bus eventbus.Bus, svc *Service) error {
	if bus == nil || svc == nil {
		return apperr.ErrGradeAggregationFailed
	}
	err := bus.Subscribe(contracts.SubjectTeachingGradeUpdated, "grade-center", func(ctx context.Context, data []byte) error {
		var evt contracts.TeachingGradeUpdatedEvent
		if err := eventbus.Decode(data, &evt, apperr.ErrGradeAggregationFailed); err != nil {
			return err
		}
		return svc.HandleGradeUpdated(ctx, evt)
	})
	if err != nil {
		return apperr.ErrGradeAggregationFailed.WithCause(err)
	}
	return nil
}
