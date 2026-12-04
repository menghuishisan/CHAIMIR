// apperr 定义全平台统一应用错误体系,区分用户向响应与内部错误链。
package apperr

import (
	"errors"
	"fmt"
)

// Error 是跨 HTTP/API 边界传递的应用错误。
type Error struct {
	code    string
	message string
	cause   error
}

// New 构造不带内部原因的应用错误模板。
func New(code string, userMessage string) *Error {
	return &Error{code: code, message: userMessage}
}

// Error 只返回稳定错误码和用户向文案,避免 err.Error 被响应或业务状态误用时泄露内部原因。
func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("[%s] %s", e.code, e.message)
}

// UserCode 返回稳定错误码,供前端按码做跳转、重试或提示策略。
func (e *Error) UserCode() string {
	if e == nil {
		return CodeInternal
	}
	return e.code
}

// UserMessage 返回用户向提示文案。
func (e *Error) UserMessage() string {
	if e == nil {
		return MessageInternal
	}
	return e.message
}

// Unwrap 暴露内部错误链给日志和 errors.Is/As,但响应层不得输出该原因。
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

// Is 按稳定错误码识别同类应用错误,使 WithCause 后仍可用 errors.Is 判断模板。
func (e *Error) Is(target error) bool {
	other, ok := target.(*Error)
	return ok && e != nil && other != nil && e.code != "" && e.code == other.code
}

// WithCause 基于错误模板包裹底层原因,保留排障链路。
func (e *Error) WithCause(cause error) *Error {
	if e == nil {
		return ErrInternal.WithCause(cause)
	}
	return &Error{code: e.code, message: e.message, cause: cause}
}

// AsAppError 沿用应用错误的公开信息，保留外层操作说明与并列原因。
func AsAppError(err error) *Error {
	if err == nil {
		return nil
	}
	if ae, ok := err.(*Error); ok {
		return ae
	}
	if ae, ok := errors.AsType[*Error](err); ok {
		return ae.WithCause(err)
	}
	return ErrInternal.WithCause(err)
}

// As 从任意 error 提取 *Error;非应用错误返回 false。
func As(err error) (*Error, bool) {
	if ae, ok := errors.AsType[*Error](err); ok {
		return ae, true
	}
	return nil, false
}
