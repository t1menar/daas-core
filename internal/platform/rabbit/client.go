package rabbit

import (
	"context"
	"errors"
	"net"
	"sync"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
)

var errUnavailable = errors.New("rabbit: недоступен")

// Ping открывает AMQP и сразу закрывает соединение. Текст ошибки не содержит URL.
func Ping(ctx context.Context, rawURL string, heartbeat time.Duration) error {
	conn, err := dial(ctx, rawURL, heartbeat)
	if err != nil {
		return errUnavailable
	}
	if err := conn.Close(); err != nil {
		return errUnavailable
	}
	return nil
}

// Message это публикация в обмен. Expiration задаётся в миллисекундах, пустая строка значит без паузы.
type Message struct {
	Exchange   string
	RoutingKey string
	Body       []byte
	Expiration string
}

// Delivery это одно полученное сообщение. Ack и Nack подтверждают его брокеру.
type Delivery struct {
	Body []byte
	Ack  func() error
	Nack func(requeue bool) error
}

// Client держит соединение и объявляет обмены и очереди DaaS.
type Client struct {
	url       string
	heartbeat time.Duration
	mu        sync.Mutex
	conn      *amqp.Connection
	pub       *amqp.Channel
}

// NewClient сохраняет URL. Соединение открывается на первый вызов.
func NewClient(rawURL string, heartbeat time.Duration) *Client {
	return &Client{url: rawURL, heartbeat: heartbeat}
}

// Close закрывает соединение. Повторный вызов безопасен.
func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.resetLocked()
	return nil
}

// Declare объявляет обмены и очереди. Ошибка не содержит URL.
func (c *Client) Declare(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.ensureConn(ctx); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errUnavailable
	}
	return nil
}

// Publish отправляет JSON в обмен и ждёт confirm. Ошибка не содержит URL.
func (c *Client) Publish(ctx context.Context, msg Message) error {
	if err := ctx.Err(); err != nil {
		return errUnavailable
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.ensureConn(ctx); err != nil {
		if ctx.Err() != nil {
			return errUnavailable
		}
		return errUnavailable
	}
	publishing := amqp.Publishing{
		ContentType:  "application/json",
		DeliveryMode: amqp.Persistent,
		Body:         msg.Body,
		Expiration:   msg.Expiration,
	}
	if err := c.pub.PublishWithContext(ctx, msg.Exchange, msg.RoutingKey, false, false, publishing); err != nil {
		c.resetLocked()
		return errUnavailable
	}
	return nil
}

// resolvePrefetch это prefetch очереди q.resolve из graph.md.
const resolvePrefetch = 4

// ConsumeDLQ читает q.dlq с prefetch 1, пока контекст не отменён.
func (c *Client) ConsumeDLQ(ctx context.Context, handle func(context.Context, Delivery) error) error {
	return c.consume(ctx, "q.dlq", "dlq-ingest", 1, handle)
}

// ConsumeResolve читает q.resolve с prefetch 4, пока контекст не отменён.
func (c *Client) ConsumeResolve(ctx context.Context, handle func(context.Context, Delivery) error) error {
	return c.consume(ctx, "q.resolve", "resolver", resolvePrefetch, handle)
}

func (c *Client) consume(ctx context.Context, queue, consumer string, prefetch int, handle func(context.Context, Delivery) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ch, err := c.consumeChannel(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errUnavailable
	}
	var closeOnce sync.Once
	closeCh := func() {
		closeOnce.Do(func() { _ = ch.Close() })
	}
	defer closeCh()
	// Закрытие канала вытаскивает Ack из ожидания, когда контекст уже отменён.
	released := make(chan struct{})
	defer close(released)
	go func() {
		select {
		case <-ctx.Done():
			closeCh()
		case <-released:
		}
	}()
	if err := ch.Qos(prefetch, 0, false); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errUnavailable
	}
	msgs, err := ch.ConsumeWithContext(ctx, queue, consumer, false, false, false, false, nil)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errUnavailable
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case d, ok := <-msgs:
			if !ok {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return errUnavailable
			}
			delivery := Delivery{
				Body: d.Body,
				Ack:  func() error { return d.Ack(false) },
				Nack: func(requeue bool) error { return d.Nack(false, requeue) },
			}
			if err := handle(ctx, delivery); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return err
			}
		}
	}
}

func (c *Client) consumeChannel(ctx context.Context) (*amqp.Channel, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.ensureConn(ctx); err != nil {
		return nil, err
	}
	return c.conn.Channel()
}

func (c *Client) ensureConn(ctx context.Context) error {
	if c.conn != nil && !c.conn.IsClosed() && c.pub != nil {
		return nil
	}
	c.resetLocked()
	conn, err := dial(ctx, c.url, c.heartbeat)
	if err != nil {
		return err
	}
	ch, err := conn.Channel()
	if err != nil {
		_ = conn.Close()
		return err
	}
	if err := declareTopology(ch); err != nil {
		_ = conn.Close()
		return err
	}
	c.conn = conn
	c.pub = ch
	return nil
}

func (c *Client) resetLocked() {
	if c.conn != nil {
		_ = c.conn.Close()
	}
	c.conn = nil
	c.pub = nil
}

func declareTopology(ch *amqp.Channel) error {
	for _, name := range []string{"daas.jobs", "daas.retry", "daas.dlx"} {
		if err := ch.ExchangeDeclare(name, "topic", true, false, false, false, nil); err != nil {
			return err
		}
	}
	bindings := []struct {
		queue    string
		exchange string
		key      string
		args     amqp.Table
	}{
		{queue: "q.init", exchange: "daas.jobs", key: "job.init"},
		{queue: "q.update", exchange: "daas.jobs", key: "job.update"},
		{queue: "q.reanalyze", exchange: "daas.jobs", key: "job.reanalyze"},
		{queue: "q.diagnose", exchange: "daas.jobs", key: "job.diagnose"},
		{queue: "q.index", exchange: "daas.jobs", key: "job.index"},
		{queue: "q.resolve", exchange: "daas.jobs", key: "job.resolve"},
		{queue: "q.retry", exchange: "daas.retry", key: "job.#", args: amqp.Table{"x-dead-letter-exchange": "daas.jobs"}},
		{queue: "q.dlq", exchange: "daas.dlx", key: "dlq.job"},
	}
	for _, item := range bindings {
		if _, err := ch.QueueDeclare(item.queue, true, false, false, false, item.args); err != nil {
			return err
		}
		if err := ch.QueueBind(item.queue, item.key, item.exchange, false, nil); err != nil {
			return err
		}
	}
	return nil
}

func dial(ctx context.Context, rawURL string, heartbeat time.Duration) (*amqp.Connection, error) {
	return amqp.DialConfig(rawURL, amqp.Config{
		Heartbeat: heartbeat,
		Dial: func(network, addr string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		},
	})
}
