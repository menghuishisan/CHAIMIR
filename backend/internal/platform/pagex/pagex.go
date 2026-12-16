// Package pagex 统一接口与数据库查询的分页范围。
package pagex

import "math"

// maxPage 保证任意规范化 page/size 计算出的 SQL int32 offset 不会溢出。
const maxPage = math.MaxInt32 / MaxSize

// Normalize 按公开分页契约补默认值并限制 SQL 分页范围。
func Normalize[T ~int | ~int32 | ~int64](page, size T) (int, int) {
	if page <= 0 {
		page = defaultPage
	}
	if size <= 0 {
		size = defaultSize
	}
	return int(min(page, maxPage)), int(min(size, MaxSize))
}

// Int32 将规范化分页参数安全收窄为 sqlc 使用的 int32 类型。
func Int32(page, size int) (int32, int32) {
	page, size = Normalize(page, size)
	return int32(page), int32(size)
}

// LimitOffset 返回已规范化的 SQL LIMIT 和 OFFSET，避免每个仓储层重复整数乘法和收窄。
func LimitOffset(page, size int) (int32, int32) {
	page, size = Normalize(page, size)
	return int32(size), int32((page - 1) * size)
}
