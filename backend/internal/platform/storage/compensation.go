package storage

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// CompensateUpload 在明确未登记时限时清理本次对象，并保留原错误。
// 仅由最外层失败或独立旧对象清理入口创建预算；discard 必须沿用传入 context。
// registrationUncertain 由拥有本次对象登记的业务边界判定；查询未命中不能排除迟到提交。
func CompensateUpload(ctx context.Context, timeout time.Duration, cause error, registrationUncertain bool, discard func(context.Context) error) error {
	if registrationUncertain {
		return fmt.Errorf("对象登记结果未确认，保留本次对象: %w", cause)
	}
	if timeout <= 0 {
		return errors.Join(cause, fmt.Errorf("上传补偿缺少有效超时，保留本次对象"))
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	if err := discard(ctx); err != nil {
		return errors.Join(cause, err)
	}
	return cause
}
