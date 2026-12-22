package mqttlink

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"time"

	"github.com/eclipse/paho.golang/packets"
	"github.com/eclipse/paho.golang/paho"
)

// Credentials and pinned addresses are supplied by the trusted endpoint
// loader. Only Config can be stored in a user-visible record.
type Endpoint struct {
	Config
	ID, Host, Pinned, CredentialVersion, Password string
	Revision                                      int64
}

var (
	ErrTLS          = errors.New("证书或主机名校验失败")
	ErrDial         = errors.New("无法连接 Broker")
	ErrAuth         = errors.New("Broker 拒绝 MQTT 连接，请检查凭据和客户端策略")
	ErrSubscription = errors.New("无法订阅全部接入主题，请检查 Broker ACL")
	ErrPublish      = errors.New("未收到 Broker 发布确认")
)

type Client struct {
	*paho.Client
	conn net.Conn
}

func (c *Client) Close() { _ = c.conn.Close() }

func (e Endpoint) dial(ctx context.Context) (net.Conn, error) {
	if e.Transport == "WSS" {
		return e.dialWebSocket(ctx)
	}
	if e.Transport != "" && e.Transport != "TLS" {
		return nil, ErrDial
	}
	d := tls.Dialer{Config: &tls.Config{MinVersion: tls.VersionTLS12, ServerName: e.Host}}
	conn, err := d.DialContext(ctx, "tcp", e.Pinned)
	if err != nil {
		var verify *tls.CertificateVerificationError
		if errors.As(err, &verify) {
			return nil, ErrTLS
		}
		return nil, ErrDial
	}
	return conn, nil
}

func Connect(ctx context.Context, e Endpoint, clientID string, receive func(*paho.Publish)) (*Client, error) {
	conn, err := e.dial(ctx)
	if err != nil {
		return nil, err
	}
	config := paho.ClientConfig{Conn: packets.NewThreadSafeConn(conn), ClientID: clientID, PacketTimeout: 5 * time.Second}
	if receive != nil {
		config.OnPublishReceived = []func(paho.PublishReceived) (bool, error){func(r paho.PublishReceived) (bool, error) {
			receive(r.Packet)
			return true, nil
		}}
	}
	c := paho.NewClient(config)
	// No persistent outbound queue. In particular, reconnecting cannot replay
	// a partially acknowledged control operation.
	limit := uint32(36 << 10)
	inFlight := uint16(16)
	ack, err := c.Connect(ctx, &paho.Connect{CleanStart: true, KeepAlive: 20, ClientID: clientID, UsernameFlag: true, PasswordFlag: true, Username: e.Username, Password: []byte(e.Password), Properties: &paho.ConnectProperties{MaximumPacketSize: &limit, ReceiveMaximum: &inFlight}})
	if err != nil || ack == nil || ack.ReasonCode != 0 {
		_ = conn.Close()
		return nil, ErrAuth
	}
	return &Client{c, conn}, nil
}

func (c *Client) SubscribeTopics(ctx context.Context, topics []string) error {
	sub := &paho.Subscribe{Properties: &paho.SubscribeProperties{}}
	for _, topic := range topics {
		sub.Subscriptions = append(sub.Subscriptions, paho.SubscribeOptions{Topic: topic, QoS: 1, RetainAsPublished: true, NoLocal: true})
	}
	a, e := c.Subscribe(ctx, sub)
	if e != nil || a == nil || len(a.Reasons) != len(topics) {
		return ErrSubscription
	}
	for _, v := range a.Reasons {
		if v != 1 {
			return ErrSubscription
		}
	}
	return nil
}

func (c *Client) PublishFrame(ctx context.Context, topic string, body []byte, retain bool, expiry uint32) error {
	props := &paho.PublishProperties{ContentType: "application/json"}
	if expiry > 0 {
		props.MessageExpiry = &expiry
	}
	ack, err := c.Publish(ctx, &paho.Publish{Topic: topic, Payload: body, QoS: 1, Retain: retain, Properties: props})
	if err != nil || ack == nil || ack.ReasonCode >= 0x80 {
		return ErrPublish
	}
	return nil
}
