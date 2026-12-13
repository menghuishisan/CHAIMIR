// eventbus 封装唯一JetStream持久事件总线,用于跨模块反向通知和重启后恢复。
package eventbus

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
	"uuid"

	"chaimir/internal/platform/config"
	"chaimir/pkg/apperr"
	"chaimir/pkg/jsonvalue"
	"chaimir/pkg/logging"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// Bus 定义事件总线的统一接口,便于装配和测试。
type Bus interface {
	// Publish 等待broker持久接收确认,不代表业务handler已完成。
	Publish(ctx context.Context, subject string, payload any) error
	// Subscribe 以主题和稳定队列标识注册持久订阅。
	Subscribe(subject, queue string, handler Handler) error
	// SubscribeFanout 为当前进程建立临时消费，只接收新信号。
	SubscribeFanout(subject string, handler Handler) error
}

// ManagedBus 由组合根管理消费、业务收尾与连接的关闭顺序。
type ManagedBus interface {
	Bus
	// StopConsumers 停止并等待全部消费，保留连接供业务收尾发布；清理错误由 Close 汇总。
	StopConsumers()
	// Close 等待消费退出后关闭连接，返回消费及连接释放失败。
	Close() error
}

// Handler 处理一条事件消息。
type Handler func(ctx context.Context, data []byte) error

type natsBus struct {
	conn          *nats.Conn
	js            jetstream.JetStream
	cfg           deliveryConfig
	ctx           context.Context
	cancel        context.CancelFunc
	mu            sync.Mutex
	stopping      bool
	consumerStops []func() error
	stopOnce      sync.Once
	stopErr       error
	closeOnce     sync.Once
	closeErr      error
}

// startConsumer 在注册锁内启动投递，临时消费由启动失败或 StopConsumers 中的一方回收。
func (b *natsBus) startConsumer(consumer jetstream.Consumer, subject, queue string, handler Handler, cleanup func() error) error {
	subCtx, cancel := context.WithCancel(b.ctx)
	consume, err := consumer.Consume(func(msg jetstream.Msg) {
		b.handleMessage(subCtx, subject, queue, msg, handler)
	}, jetstream.PullMaxMessages(1), jetstream.ConsumeErrHandler(func(_ jetstream.ConsumeContext, err error) {
		message := "持久事件消费连接异常"
		if queue == "fanout" {
			message = "广播消费连接异常"
		}
		logging.ErrorContext(subCtx, message, err, slog.String("subject", subject), slog.String("queue", queue))
	}))
	if err != nil {
		cancel()
		startErr := fmt.Errorf("订阅事件 %s/%s 失败: %w", subject, queue, err)
		if cleanup != nil {
			if deleteErr := cleanup(); deleteErr != nil {
				return errors.Join(startErr, fmt.Errorf("删除未使用的广播消费失败: %w", deleteErr))
			}
		}
		return startErr
	}
	done := consume.Closed()
	b.consumerStops = append(b.consumerStops, func() error {
		cancel()
		consume.Stop()
		<-done
		if cleanup != nil {
			return cleanup()
		}
		return nil
	})
	return nil
}

// New 连接NATS并建立唯一持久流;不可用或配置冲突时启动失败。
func New(cfg config.NATSConfig) (ManagedBus, error) {
	if strings.TrimSpace(cfg.URL) == "" || cfg.ReconnectWaitSeconds <= 0 || cfg.RequestTimeoutMs <= 0 || cfg.ConsumerAckWaitSeconds <= 0 || cfg.ConsumerRetryMax <= 0 || cfg.ConsumerRetryDelayMs <= 0 ||
		cfg.StreamMaxBytes <= 0 || cfg.StreamMaxAgeSeconds <= 0 || cfg.DeadLetterMaxBytes <= 0 || cfg.StreamReplicas < 1 || cfg.StreamReplicas > 5 ||
		strings.TrimSpace(cfg.StreamName) == "" || len(cfg.StreamSubjects) == 0 || !concreteSubject(cfg.DeadLetterPrefix) {
		return nil, fmt.Errorf("事件总线持久交付配置非法")
	}
	opts := []nats.Option{
		nats.Name("chaimir-backend"),
		nats.MaxReconnects(-1),
		nats.ReconnectWait(time.Duration(cfg.ReconnectWaitSeconds) * time.Second),
	}
	if cfg.Token != "" {
		opts = append(opts, nats.Token(cfg.Token))
	}
	conn, err := nats.Connect(cfg.URL, opts...)
	if err != nil {
		return nil, fmt.Errorf("连接 NATS 失败: %w", err)
	}
	js, err := jetstream.New(conn)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("建立JetStream客户端失败: %w", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	b := &natsBus{conn: conn, js: js, cfg: newDeliveryConfig(cfg), ctx: ctx, cancel: cancel}
	// 两个流独立保留;容量满拒绝新写,死信不随业务保留期删除。
	for _, stream := range []jetstream.StreamConfig{
		{Name: cfg.StreamName, Subjects: cfg.StreamSubjects, Storage: jetstream.FileStorage, Retention: jetstream.LimitsPolicy,
			Discard: jetstream.DiscardNew, MaxBytes: cfg.StreamMaxBytes, MaxAge: time.Duration(cfg.StreamMaxAgeSeconds) * time.Second, Replicas: cfg.StreamReplicas},
		{Name: cfg.StreamName + "_DEAD", Subjects: []string{cfg.DeadLetterPrefix + ".>"}, Storage: jetstream.FileStorage,
			Retention: jetstream.LimitsPolicy, Discard: jetstream.DiscardNew, MaxBytes: cfg.DeadLetterMaxBytes, Replicas: cfg.StreamReplicas},
	} {
		requestCtx, requestCancel := b.requestContext(ctx)
		_, err = js.CreateOrUpdateStream(requestCtx, stream)
		requestCancel()
		if err != nil {
			closeErr := b.Close()
			return nil, errors.Join(fmt.Errorf("建立持久事件流 %s 失败: %w", stream.Name, err), closeErr)
		}
	}
	return b, nil
}

// Publish 序列化事件并等待指定业务流持久ACK,不使用Core发送路径。
func (b *natsBus) Publish(ctx context.Context, subject string, payload any) error {
	if b == nil || b.js == nil {
		return fmt.Errorf("事件总线未初始化")
	}
	subject = strings.TrimSpace(subject)
	if !concreteSubject(subject) || subject == b.cfg.deadPrefix || strings.HasPrefix(subject, b.cfg.deadPrefix+".") {
		return fmt.Errorf("业务事件主题非法")
	}
	data, eventID, err := marshalEventPayload(ctx, payload)
	if err != nil {
		return fmt.Errorf("事件序列化失败: %w", err)
	}
	requestCtx, cancel := b.requestContext(ctx)
	defer cancel()
	opts := []jetstream.PublishOpt{jetstream.WithExpectStream(b.cfg.stream)}
	if eventID != "" {
		opts = append(opts, jetstream.WithMsgID(subject+":"+eventID))
	}
	if _, err := b.js.Publish(requestCtx, subject, data, opts...); err != nil {
		return fmt.Errorf("持久发布事件 %s 失败: %w", subject, err)
	}
	return nil
}

// Subscribe 使用主题和队列的稳定摘要创建durable,从保留事件最早处恢复。
func (b *natsBus) Subscribe(subject, queue string, handler Handler) error {
	if b == nil || b.js == nil {
		return fmt.Errorf("事件总线未初始化")
	}
	subject = strings.TrimSpace(subject)
	queue = strings.TrimSpace(queue)
	if !concreteSubject(subject) {
		return fmt.Errorf("事件主题非法")
	}
	if queue == "" {
		return fmt.Errorf("持久事件订阅必须提供稳定队列标识")
	}
	if handler == nil {
		return fmt.Errorf("事件处理器不能为空")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stopping {
		return fmt.Errorf("事件总线已停止接收订阅")
	}
	name := durableName(subject, queue)
	requestCtx, requestCancel := b.requestContext(b.ctx)
	consumer, err := b.js.CreateOrUpdateConsumer(requestCtx, b.cfg.stream, jetstream.ConsumerConfig{
		Durable: name, FilterSubject: subject, DeliverPolicy: jetstream.DeliverAllPolicy, AckPolicy: jetstream.AckExplicitPolicy,
		AckWait: b.cfg.ackWait, MaxDeliver: -1, MaxAckPending: 1,
	})
	requestCancel()
	if err != nil {
		return fmt.Errorf("建立持久订阅 %s/%s 失败: %w", subject, queue, err)
	}
	return b.startConsumer(consumer, subject, queue, handler, nil)
}

// SubscribeFanout 为当前进程建立独立临时消费,确保所有在线进程都收到信号。
func (b *natsBus) SubscribeFanout(subject string, handler Handler) error {
	if b == nil || b.js == nil {
		return fmt.Errorf("事件总线未初始化")
	}
	subject = strings.TrimSpace(subject)
	if !concreteSubject(subject) {
		return fmt.Errorf("广播主题非法")
	}
	if handler == nil {
		return fmt.Errorf("广播处理器不能为空")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stopping {
		return fmt.Errorf("事件总线已停止接收订阅")
	}
	requestCtx, requestCancel := b.requestContext(b.ctx)
	consumer, err := b.js.CreateConsumer(requestCtx, b.cfg.stream, jetstream.ConsumerConfig{
		FilterSubject: subject, DeliverPolicy: jetstream.DeliverNewPolicy, AckPolicy: jetstream.AckExplicitPolicy,
		AckWait: b.cfg.ackWait, MaxDeliver: -1, InactiveThreshold: b.cfg.inactiveThreshold,
	})
	requestCancel()
	if err != nil {
		return fmt.Errorf("建立广播消费 %s 失败: %w", subject, err)
	}
	info := consumer.CachedInfo()
	if info == nil || info.Name == "" {
		return fmt.Errorf("广播消费 %s 缺少服务端名称", subject)
	}
	name := info.Name
	return b.startConsumer(consumer, subject, "fanout", handler, func() error { return b.deleteFanoutConsumer(name) })
}

func (b *natsBus) deleteFanoutConsumer(name string) error {
	ctx, cancel := b.requestContext(context.Background())
	defer cancel()
	err := b.js.DeleteConsumer(ctx, b.cfg.stream, name)
	if errors.Is(err, jetstream.ErrConsumerNotFound) {
		return nil
	}
	return err
}

// StopConsumers 取消并等待全部处理器，连接保持可发布以完成业务收尾。
func (b *natsBus) StopConsumers() {
	if b == nil || b.conn == nil {
		return
	}
	b.stopOnce.Do(func() {
		b.mu.Lock()
		b.stopping = true
		stops := b.consumerStops
		b.consumerStops = nil
		b.mu.Unlock()
		b.cancel()
		var tasks sync.WaitGroup
		failures := make([]error, len(stops))
		for i, stop := range stops {
			tasks.Go(func() {
				if err := stop(); err != nil {
					failures[i] = fmt.Errorf("停止事件订阅失败: %w", err)
				}
			})
		}
		tasks.Wait()
		b.stopErr = errors.Join(failures...)
	})
}

// Close 等待消费结束并释放连接，未确认消息保留重投。
func (b *natsBus) Close() error {
	if b == nil || b.conn == nil {
		return nil
	}
	b.closeOnce.Do(func() {
		b.StopConsumers()
		b.closeErr = b.stopErr
		if err := b.conn.FlushTimeout(b.cfg.requestTimeout); err != nil {
			b.closeErr = errors.Join(b.closeErr, fmt.Errorf("刷新事件总线连接失败: %w", err))
		}
		b.conn.Close()
	})
	return b.closeErr
}

// durableName 在不同副本/重启间保持同一主题与队列的唯一消费身份。
func durableName(subject, queue string) string {
	return fmt.Sprintf("c_%x", sha256.Sum256([]byte(subject+"\x00"+queue)))
}

// concreteSubject 限定发布/订阅为单个业务主题,拒绝系统主题与通配注入。
func concreteSubject(subject string) bool {
	if subject == "" || strings.HasPrefix(subject, "$") || strings.ContainsAny(subject, " \t\r\n*>") {
		return false
	}
	for token := range strings.SplitSeq(subject, ".") {
		if token == "" {
			return false
		}
	}
	return true
}

// Decode 统一解码事件 payload,保留调用方给出的模块错误语义。
func Decode[T any](data []byte, dst *T, invalid *apperr.Error) error {
	if invalid == nil {
		invalid = apperr.ErrInternal
	}
	if dst == nil {
		return invalid.WithCause(errors.New("事件解码目标不能为空"))
	}
	if err := jsonvalue.DecodeKnownFields(data, &dst); err != nil {
		return invalid.WithCause(err)
	}
	if dst == nil {
		return invalid.WithCause(errors.New("事件不能为 null"))
	}
	return nil
}

// 只投影路由元数据，租户 0 表示平台，缺失或 null 不能当成平台事件。
type eventMetadata struct {
	TenantID *int64 `json:"tenant_id"`
	TraceID  string `json:"trace_id"`
	EventID  string `json:"event_id"`
}

func readMetadata(data []byte) (eventMetadata, error) {
	var meta eventMetadata
	if err := jsonvalue.Decode(data, &meta); err != nil {
		return eventMetadata{}, fmt.Errorf("解析事件元数据失败: %w", err)
	}
	if meta.TenantID == nil || *meta.TenantID < 0 {
		return eventMetadata{}, errors.New("事件载荷缺少有效 tenant_id")
	}
	return meta, nil
}

// 只有发布方需要补齐追踪号时才重写对象，业务字段不经动态数值转换。
func marshalEventPayload(ctx context.Context, payload any) ([]byte, string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, "", err
	}
	meta, err := readMetadata(raw)
	if err != nil {
		return nil, "", err
	}
	if strings.TrimSpace(meta.TraceID) != "" {
		return raw, meta.EventID, nil
	}
	trace := logging.TraceFromContext(ctx)
	if strings.TrimSpace(trace) == "" {
		return nil, "", errors.New("事件载荷缺少 trace_id")
	}
	var fields map[string]json.RawMessage
	if err := jsonvalue.Decode(raw, &fields); err != nil {
		return nil, "", err
	}
	fields["trace_id"], err = json.Marshal(trace)
	if err != nil {
		return nil, "", err
	}
	raw, err = json.Marshal(fields)
	return raw, meta.EventID, err
}

// 无效元数据只在排障上下文生成追踪号，不交给业务处理器。
func eventContext(ctx context.Context, data []byte) (context.Context, error) {
	meta, err := readMetadata(data)
	if err == nil && strings.TrimSpace(meta.TraceID) == "" {
		err = errors.New("事件载荷缺少 trace_id")
	}
	if err != nil {
		ctx = logging.WithTrace(ctx, uuid.New().String())
		ctx = logging.WithAttrs(ctx, slog.Int64("tenant_id", 0), slog.String("operation_scope", "event_metadata_validation"))
		return ctx, err
	}
	ctx = logging.WithTrace(ctx, meta.TraceID)
	return logging.WithAttrs(ctx, slog.Int64("tenant_id", *meta.TenantID)), nil
}
