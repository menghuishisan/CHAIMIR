// intx 提供经过边界检查的整数收窄转换，供配置、外部输入和持久化边界复用。
package intx

import "math"

// Int32 将有符号输入安全收窄为 int32。
func Int32[T ~int | ~int64](value T) (int32, bool) {
	if value < math.MinInt32 || value > math.MaxInt32 {
		return 0, false
	}
	return int32(value), true
}

// Int16 将有符号输入安全收窄为 int16。
func Int16[T ~int | ~int64](value T) (int16, bool) {
	if value < math.MinInt16 || value > math.MaxInt16 {
		return 0, false
	}
	return int16(value), true
}
