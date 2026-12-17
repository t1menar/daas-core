package rabbit

import (
	"context"
	"errors"
	"net"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
)

var errUnavailable = errors.New("rabbit: недоступен")

// Ping открывает AMQP и сразу закрывает соединение. Текст ошибки не содержит URL.
func Ping(ctx context.Context, rawURL string, heartbeat time.Duration) error {
	conn, err := amqp.DialConfig(rawURL, amqp.Config{
		Heartbeat: heartbeat,
		Dial: func(network, addr string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		},
	})
	if err != nil {
		return errUnavailable
	}
	if err := conn.Close(); err != nil {
		return errUnavailable
	}
	return nil
}
