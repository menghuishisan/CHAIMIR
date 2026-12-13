// Package ids 负责内部整数 ID 与公开十进制字符串之间的转换。
package ids

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"strconv"
)

// ID 是公开 HTTP/WS JSON 使用的雪花 ID 类型，始终编码为十进制字符串。
type ID int64

var (
	_ jsonv2.MarshalerTo     = ID(0)
	_ jsonv2.UnmarshalerFrom = (*ID)(nil)
)

// Format 把 int64 雪花 ID 转成字符串,避免前端 Number 精度损失。
func Format(id int64) string {
	return strconv.FormatInt(id, 10)
}

// Parse 把外部规范十进制字符串 ID 解析为正整数，拒绝空白、符号、前导零和非正数。
func Parse(v string) (int64, bool) {
	if v == "" || v[0] < '1' || v[0] > '9' {
		return 0, false
	}
	id, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return 0, false
	}
	return id, true
}

// Int64 返回供模块 service 与数据库层使用的内部表示。
func (id ID) Int64() int64 {
	return int64(id)
}

// String 返回规范十进制字符串。
func (id ID) String() string {
	return Format(int64(id))
}

// MarshalJSONTo 通过 json/v2 编码为规范十进制字符串。
func (id ID) MarshalJSONTo(enc *jsontext.Encoder) error {
	if id <= 0 {
		return errors.New("雪花 ID 必须为正整数")
	}
	return enc.WriteToken(jsontext.String(id.String()))
}

// UnmarshalJSONFrom 只接受规范十进制 JSON 字符串，不兼容 JSON number。
func (id *ID) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	if id == nil {
		return errors.New("雪花 ID 接收目标不能为空")
	}
	token, err := dec.ReadToken()
	if err != nil {
		return err
	}
	if token.Kind() != '"' {
		return errors.New("雪花 ID 必须使用 JSON 字符串")
	}
	return id.UnmarshalText([]byte(token.String()))
}

// MarshalText 为 JSON、查询参数和结构化日志提供规范十进制表示。
func (id ID) MarshalText() ([]byte, error) {
	if id <= 0 {
		return nil, errors.New("雪花 ID 必须为正整数")
	}
	return strconv.AppendInt(nil, int64(id), 10), nil
}

// UnmarshalText 严格解析查询参数中的规范十进制 ID。
func (id *ID) UnmarshalText(data []byte) error {
	if id == nil {
		return errors.New("雪花 ID 接收目标不能为空")
	}
	parsed, ok := Parse(string(data))
	if !ok {
		return errors.New("雪花 ID 必须为规范十进制正整数字符串")
	}
	*id = ID(parsed)
	return nil
}
