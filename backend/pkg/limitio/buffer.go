// Package limitio 为并发输出流提供有界捕获。
package limitio

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"
)

// ErrLimitExceeded 表示输出流超过调用方配置的字节上限。
var ErrLimitExceeded = errors.New("stream output limit exceeded")

type buffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
	limit  int64
	cancel context.CancelCauseFunc
}

// Capture 分别限制两个输出流的字节数，并在任一路超限时取消执行。
// run 须使用传入的上下文停止执行。
func Capture(parent context.Context, limit int64, run func(context.Context, io.Writer, io.Writer) error) ([]byte, []byte, error) {
	if limit <= 0 {
		return nil, nil, ErrLimitExceeded
	}
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	if err := context.Cause(ctx); err != nil {
		return nil, nil, err
	}
	out := buffer{limit: limit, cancel: cancel}
	errOut := buffer{limit: limit, cancel: cancel}
	err := run(ctx, &out, &errOut)
	stdout, stderr := out.finish(), errOut.finish()
	if cause := context.Cause(ctx); cause != nil && !errors.Is(err, cause) {
		err = errors.Join(err, cause)
	}
	return stdout, stderr, err
}

func (b *buffer) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cancel == nil {
		return 0, io.ErrClosedPipe
	}
	remaining := b.limit - int64(b.buffer.Len())
	if int64(len(data)) > remaining {
		written, _ := b.buffer.Write(data[:remaining])
		b.cancel(ErrLimitExceeded)
		return written, ErrLimitExceeded
	}
	return b.buffer.Write(data)
}

// client-go 在取消时可先返回，随后才退出复制协程。交出字节前封住后续写入。
func (b *buffer) finish() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.cancel = nil
	return b.buffer.Bytes()
}
