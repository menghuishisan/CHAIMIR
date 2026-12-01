// Package logging 配置结构化日志并统一错误脱敏。
package logging

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"regexp"
	"strings"

	"chaimir/pkg/apperr"
	"chaimir/pkg/privacy"
)

type attrsCtxKey struct{}

const traceKey = "trace_id"

// WithTrace 把追踪编号交给通用日志上下文保存。
func WithTrace(ctx context.Context, traceID string) context.Context {
	return WithAttrs(ctx, slog.String(traceKey, traceID))
}

// TraceFromContext 返回日志、事件和响应共用的追踪编号。
func TraceFromContext(ctx context.Context) string {
	attrs, _ := ctx.Value(attrsCtxKey{}).([]slog.Attr)
	for _, attr := range attrs {
		if attr.Key == traceKey && attr.Value.Kind() == slog.KindString {
			return attr.Value.String()
		}
	}
	return ""
}

type errorCloser interface {
	Close() error
}

type Settings struct {
	level slog.Level
	text  bool
}

// ParseSettings 校验各进程共用的日志配置。
func ParseSettings(level, format string) (Settings, error) {
	var cfg Settings
	var levelErr, formatErr error
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug":
		cfg.level = slog.LevelDebug
	case "info":
		cfg.level = slog.LevelInfo
	case "warn":
		cfg.level = slog.LevelWarn
	case "error":
		cfg.level = slog.LevelError
	default:
		levelErr = errors.New("LOG_LEVEL 必须为 debug、info、warn 或 error")
	}
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "json":
	case "text":
		cfg.text = true
	default:
		formatErr = errors.New("LOG_FORMAT 必须为 json 或 text")
	}
	return cfg, errors.Join(levelErr, formatErr)
}

// Setup 使用已校验的配置初始化全局 slog logger。
func Setup(cfg Settings) {
	opts := &slog.HandlerOptions{Level: cfg.level, ReplaceAttr: redactAttr}
	if cfg.text {
		slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, opts)))
		return
	}
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, opts)))
}

// WithAttrs 把通用定位字段追加到 context,供响应层、平台层和业务层统一写日志。
func WithAttrs(ctx context.Context, attrs ...slog.Attr) context.Context {
	if len(attrs) == 0 {
		return ctx
	}
	return context.WithValue(ctx, attrsCtxKey{}, AttrsFromContext(ctx, attrs...))
}

// AttrsFromContext 返回独立的属性切片，局部操作的同名字段覆盖继承值。
func AttrsFromContext(ctx context.Context, extra ...slog.Attr) []slog.Attr {
	base, _ := ctx.Value(attrsCtxKey{}).([]slog.Attr)
	out := make([]slog.Attr, len(base), len(base)+len(extra))
	copy(out, base)
	for _, attr := range extra {
		index := -1
		// 空名字用于展开 slog 的匿名分组，允许重复。
		if attr.Key != "" {
			for i := range out {
				if out[i].Key == attr.Key {
					index = i
					break
				}
			}
		}
		if index >= 0 {
			out[index] = attr
		} else {
			out = append(out, attr)
		}
	}
	return out
}

// ErrorContext 写统一错误日志:上下文字段来自 context,错误链先脱敏再落盘。
func ErrorContext(ctx context.Context, msg string, err error, attrs ...slog.Attr) {
	all := AttrsFromContext(ctx, attrs...)
	all = append(all, slog.String("error", ErrorText(err)))
	slog.Default().LogAttrs(ctx, slog.LevelError, msg, all...)
}

// CloseContext 关闭带错误返回的资源并记录失败,避免 defer Close() 静默吞掉生产诊断信号。
func CloseContext(ctx context.Context, msg string, closer errorCloser, attrs ...slog.Attr) {
	if closer == nil {
		return
	}
	if err := closer.Close(); err != nil {
		ErrorContext(ctx, msg, err, attrs...)
	}
}

// ErrorText returns the redacted cause chain for operator diagnostics only.
func ErrorText(err error) string {
	if err == nil {
		return ""
	}
	text := SanitizeError(errorChain(err))
	// Private diagnostics also go into PostgreSQL text and JSONB columns.
	return strings.ReplaceAll(strings.ToValidUTF8(text, "\uFFFD"), "\x00", `\x00`)
}

func errorChain(err error) string {
	outer := err.Error()
	switch wrapped := err.(type) {
	case *apperr.Error:
		// Application error messages intentionally omit the internal cause.
		if cause := wrapped.Unwrap(); cause != nil {
			return outer + ": " + errorChain(cause)
		}
	case interface{ Unwrap() []error }:
		var messages, causes []string
		for _, cause := range wrapped.Unwrap() {
			if cause != nil {
				messages = append(messages, cause.Error())
				causes = append(causes, errorChain(cause))
			}
		}
		if len(causes) > 0 {
			details := strings.Join(causes, "\n")
			if outer == strings.Join(messages, "\n") {
				return details
			}
			return outer + ": " + details
		}
	case interface{ Unwrap() error }:
		if cause := wrapped.Unwrap(); cause != nil {
			details := errorChain(cause)
			if message := cause.Error(); message != "" && strings.Contains(outer, message) {
				return strings.Replace(outer, message, details, 1)
			}
			return outer + ": " + details
		}
	}
	return outer
}

const (
	assignmentKey         = `([a-z][a-z0-9_-]*)`
	quotedAssignmentValue = `"(?:[^"\\\r\n]|\\[^\r\n])*"|'(?:[^'\\\r\n]|\\[^\r\n])*'`
)

var (
	assignmentKeyPattern = regexp.MustCompile(`(?i)["']?` + assignmentKey + `["']?\s*[=:]\s*`)
	// Shell values may concatenate quoted and bare fragments without a separator.
	assignmentValuePattern  = regexp.MustCompile(`(?i)^(?:(` + quotedAssignmentValue + `)|(?:(?:bearer|basic)\s+)?(?:[^"',;\s]+|["']))(?:` + quotedAssignmentValue + `|[^"',;\s}\]]+|["'])*`)
	connectionSecretPattern = regexp.MustCompile(`(?i)[a-z][a-z0-9+.-]*://[^:\s/@?#"\\<>{}\[\]]*:([^@/?#\s"\\<>{}\[\]]+)@`)
	connectionFieldPattern  = regexp.MustCompile(`(?i)[,;]'?` + assignmentKey + `'?[=:]`)
)

var phonePattern = regexp.MustCompile(`\b1[3-9]\d{9}\b`)

// SanitizeError 对日志错误文本做强制脱敏,覆盖 key/value、JSON 和常见连接串凭据形态。
func SanitizeError(raw string) string {
	masked := redactConnectionSecrets(raw)
	masked = redactCredentialAssignments(masked)
	return phonePattern.ReplaceAllStringFunc(masked, privacy.MaskPhone)
}

func redactConnectionSecrets(raw string) string {
	matches := connectionSecretPattern.FindAllStringSubmatchIndex(raw, -1)
	if len(matches) == 0 {
		return raw
	}
	var out strings.Builder
	end := 0
	for _, match := range matches {
		start, stop := match[2], match[3]
		if start >= end {
			out.WriteString(raw[end:start])
			out.WriteString("***")
		}
		end = max(end, stop)
		// A comma or semicolon can belong to URI userinfo or start a separate
		// credential assignment. Cover both interpretations where they overlap.
		password := raw[start:stop]
		for _, field := range connectionFieldPattern.FindAllStringSubmatchIndex(password, -1) {
			if privacy.IsCredentialKey(password[field[2]:field[3]]) {
				valueStart := start + field[1]
				if value := assignmentValuePattern.FindStringIndex(raw[valueStart:]); value != nil {
					end = max(end, valueStart+value[1])
				}
			}
		}
	}
	out.WriteString(raw[end:])
	return out.String()
}

func redactCredentialAssignments(raw string) string {
	var out strings.Builder
	end := 0
	// Only consume a value after identifying a credential key. A plain
	// diagnostic label may immediately precede a credential assignment.
	for _, key := range assignmentKeyPattern.FindAllStringSubmatchIndex(raw, -1) {
		if key[0] < end || !privacy.IsCredentialKey(raw[key[2]:key[3]]) {
			continue
		}
		start := key[1]
		value := assignmentValuePattern.FindStringSubmatchIndex(raw[start:])
		if value == nil {
			continue
		}
		out.WriteString(raw[end:start])
		quote := raw[start]
		quoted := value[2] == 0 && value[3] == value[1]
		if quoted {
			out.WriteByte(quote)
		}
		out.WriteString("***")
		if quoted {
			out.WriteByte(quote)
		}
		end = start + value[1]
	}
	if end == 0 {
		return raw
	}
	out.WriteString(raw[end:])
	return out.String()
}

// redactAttr 在 handler 输出前按字段名兜底脱敏,避免非字符串结构化字段绕过字符串规则。
func redactAttr(_ []string, attr slog.Attr) slog.Attr {
	if privacy.IsCredentialKey(attr.Key) {
		attr.Value = slog.StringValue("***")
		return attr
	}
	switch attr.Value.Kind() {
	case slog.KindString:
		attr.Value = slog.StringValue(SanitizeError(attr.Value.String()))
	case slog.KindAny:
		if err, ok := attr.Value.Any().(error); ok {
			attr.Value = slog.StringValue(ErrorText(err))
		}
	}
	return attr
}
