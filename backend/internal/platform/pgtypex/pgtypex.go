// Package pgtypex 在业务值与 PostgreSQL 可空类型之间转换。
package pgtypex

import (
	"fmt"
	"math"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

// Text 构造可空文本,会先裁剪可选输入两端空白。
func Text(v string) pgtype.Text {
	v = strings.TrimSpace(v)
	return pgtype.Text{String: v, Valid: v != ""}
}

// TextValue 读取可空文本,数据库 NULL 统一转为空字符串。
func TextValue(v pgtype.Text) string {
	if !v.Valid {
		return ""
	}
	return v.String
}

// IP 构造可空主机地址；网络前缀、端口和本地接口区域不能写入 INET。
func IP(v string) (*netip.Addr, error) {
	if v == "" {
		return nil, nil
	}
	addr, err := netip.ParseAddr(v)
	if err != nil || addr.Zone() != "" {
		return nil, fmt.Errorf("无效的客户端 IP 地址")
	}
	return &addr, nil
}

func IPValue(v *netip.Addr) string {
	if v == nil {
		return ""
	}
	return v.String()
}

// Int8 构造可空 int8,非正数按可选 ID 或过滤条件缺省处理。
func Int8(v int64) pgtype.Int8 {
	return Int8When(v, v > 0)
}

// Int8When 按显式有效标记构造可空 int8。
func Int8When(v int64, valid bool) pgtype.Int8 {
	return pgtype.Int8{Int64: v, Valid: valid}
}

// Int8Value 读取可空 int8,数据库 NULL 统一转为零值。
func Int8Value(v pgtype.Int8) int64 {
	if !v.Valid {
		return 0
	}
	return v.Int64
}

// Int2 构造可空 int2,非正数按可选过滤条件缺省处理。
func Int2(v int16) pgtype.Int2 {
	return Int2When(v, v > 0)
}

// Int2When 按显式有效标记构造可空 int2。
func Int2When(v int16, valid bool) pgtype.Int2 {
	return pgtype.Int2{Int16: v, Valid: valid}
}

// Int2Value 读取可空 int2,数据库 NULL 统一转为零值。
func Int2Value(v pgtype.Int2) int16 {
	if !v.Valid {
		return 0
	}
	return v.Int16
}

// Int4 构造有效的可空 int4 数值。
func Int4(v int32) pgtype.Int4 {
	return Int4When(v, true)
}

// Int4When 按显式有效标记构造可空 int4。
func Int4When(v int32, valid bool) pgtype.Int4 {
	return pgtype.Int4{Int32: v, Valid: valid}
}

// Int4Value 读取可空 int4,数据库 NULL 统一转为零值。
func Int4Value(v pgtype.Int4) int32 {
	if !v.Valid {
		return 0
	}
	return v.Int32
}

// Int4Ptr 从可选数值构造 PostgreSQL int4,保留 nil 与合法零分的区别。
func Int4Ptr(v *int32) pgtype.Int4 {
	if v == nil {
		return pgtype.Int4{}
	}
	return Int4(*v)
}

// Int4PtrValue 读取可空 int4 指针,数据库 NULL 不得转换为已评分的零值。
func Int4PtrValue(v pgtype.Int4) *int32 {
	if !v.Valid {
		return nil
	}
	return &v.Int32
}

// BoolPtr 从可选指针构造可空 bool。
func BoolPtr(v *bool) pgtype.Bool {
	if v == nil {
		return pgtype.Bool{}
	}
	return pgtype.Bool{Bool: *v, Valid: true}
}

// NumericScale 按指定小数位写入有限数值，-1 保留 float64 往返所需的精度。
func NumericScale(v float64, scale int) (pgtype.Numeric, error) {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return pgtype.Numeric{}, fmt.Errorf("数值不是有限数字: %v", v)
	}
	var n pgtype.Numeric
	if err := n.Scan(strconv.FormatFloat(v, 'f', scale, 64)); err != nil {
		return pgtype.Numeric{}, err
	}
	return n, nil
}

// NumericFloat64 将有限业务数值写入无固定小数位的 numeric。
func NumericFloat64(v float64) (pgtype.Numeric, error) {
	return NumericScale(v, -1)
}

// NumericValue 读取必填 PostgreSQL numeric,数据库 NULL 或非法值显式返回错误。
func NumericValue(v pgtype.Numeric) (float64, error) {
	f, err := v.Float64Value()
	if err != nil {
		return 0, fmt.Errorf("读取 numeric 失败: %w", err)
	}
	if !f.Valid {
		return 0, fmt.Errorf("必填 numeric 为空")
	}
	if math.IsNaN(f.Float64) || math.IsInf(f.Float64, 0) {
		return 0, fmt.Errorf("numeric 不是有限数字: %v", f.Float64)
	}
	return f.Float64, nil
}

// Date 构造 PostgreSQL date,零值时间按 NULL 处理。
func Date(v time.Time) pgtype.Date {
	if v.IsZero() {
		return pgtype.Date{}
	}
	return pgtype.Date{Time: v.UTC(), Valid: true}
}

// DateValue 读取 PostgreSQL date,数据库 NULL 统一转为零值时间。
func DateValue(v pgtype.Date) time.Time {
	if !v.Valid {
		return time.Time{}
	}
	return v.Time.UTC()
}

// Timestamptz 构造可空 PostgreSQL timestamptz,写库前统一剥离本地时区影响。
func Timestamptz(t time.Time) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: t.UTC(), Valid: !t.IsZero()}
}

// RequiredTimestamptz 构造必填 PostgreSQL timestamptz,用于业务已校验非空的时间字段。
func RequiredTimestamptz(t time.Time) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: t.UTC(), Valid: true}
}

// FromTimestamptz 将数据库 timestamptz 转为 Go 时间;无效值返回零值。
func FromTimestamptz(v pgtype.Timestamptz) time.Time {
	if !v.Valid {
		return time.Time{}
	}
	return v.Time.UTC()
}

// PtrFromTimestamptz 将数据库 timestamptz 转为时间指针;无效值返回 nil。
func PtrFromTimestamptz(v pgtype.Timestamptz) *time.Time {
	if !v.Valid {
		return nil
	}
	t := v.Time.UTC()
	return &t
}

// TimestamptzPtr 从可选时间指针构造 PostgreSQL timestamptz,保持 nil 与零值时间的空值语义一致。
func TimestamptzPtr(v *time.Time) pgtype.Timestamptz {
	if v == nil {
		return pgtype.Timestamptz{}
	}
	return Timestamptz(*v)
}
