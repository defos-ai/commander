package fakes

import (
	"bufio"
	"encoding/binary"
	"io"
	"net"
	"sync"
	"testing"
	"time"
)

// Methods of AMQP 0-9-1 that a test can refuse.
const (
	DeclareExchange uint32 = 40<<16 | 10
	PublishMessage  uint32 = 60<<16 | 40
)

type refusal struct {
	method   uint32
	exchange string
}

// Broker speaks just enough AMQP 0-9-1 for a publisher. Unlike RabbitMQ, it
// withholds confirmations and refuses methods when a test says so.
type Broker struct {
	listener     net.Listener
	publications chan string // exchanges
	closed       chan struct{}
	mu           sync.Mutex
	opened       int
	refused      map[refusal]uint16
	held         map[string]bool
	waiting      map[string][]func(returned bool)
}

func NewBroker(t *testing.T) *Broker {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	b := &Broker{listener: listener, publications: make(chan string, 64), closed: make(chan struct{}, 64),
		refused: make(map[refusal]uint16), held: make(map[string]bool), waiting: make(map[string][]func(bool))}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			b.mu.Lock()
			b.opened++
			b.mu.Unlock()
			go b.serve(conn)
		}
	}()
	return b
}

func (b *Broker) URL() string { return "amqp://guest:guest@" + b.listener.Addr().String() + "/" }

// Opened counts connections since the start.
func (b *Broker) Opened() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.opened
}

// Refuse closes the channel of each such method with an AMQP code; 0 accepts again.
func (b *Broker) Refuse(method uint32, exchange string, code uint16) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refused[refusal{method, exchange}] = code
}

// Hold withholds the confirmations of an exchange until Settle.
func (b *Broker) Hold(exchange string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.held[exchange] = true
}

// Settle confirms what an exchange withheld, optionally after returning it as
// unroutable, and stops withholding.
func (b *Broker) Settle(exchange string, returned bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, confirm := range b.waiting[exchange] {
		confirm(returned)
	}
	delete(b.waiting, exchange)
	delete(b.held, exchange)
}

// AwaitPublication waits until the broker has the next message of an exchange.
func (b *Broker) AwaitPublication(t *testing.T, exchange string) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case got := <-b.publications:
			if got == exchange {
				return
			}
		case <-deadline:
			t.Fatalf("nothing was published to %s", exchange)
		}
	}
}

// AwaitClosed waits until clients closed this many connections.
func (b *Broker) AwaitClosed(t *testing.T, count int) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for range count {
		select {
		case <-b.closed:
		case <-deadline:
			t.Fatal("a client connection stayed open")
		}
	}
}

func (b *Broker) publish(client *client, channel uint16, tag uint64, exchange string) {
	confirm := func(returned bool) {
		if returned {
			client.method(channel, 60, 50, uint16(312), "NO_ROUTE", exchange, "")
			client.frame(2, channel, binary.BigEndian.AppendUint16(nil, 60), make([]byte, 12))
		}
		client.method(channel, 60, 80, tag, uint8(0))
	}
	b.mu.Lock()
	held := b.held[exchange]
	if held {
		b.waiting[exchange] = append(b.waiting[exchange], confirm)
	}
	b.mu.Unlock()
	b.publications <- exchange
	if !held {
		confirm(false)
	}
}

func (b *Broker) serve(conn net.Conn) {
	defer func() { _ = conn.Close(); b.closed <- struct{}{} }()
	client := &client{conn: conn, reader: bufio.NewReader(conn)}
	if _, err := io.ReadFull(client.reader, make([]byte, 8)); err != nil {
		return
	}
	client.method(0, 10, 10, uint8(0), uint8(9), uint32(0), uint32(5), []byte("PLAIN"), uint32(5), []byte("en_US"))
	published, tags := make(map[uint16]string), make(map[uint16]uint64)
	for {
		kind, channel, payload, err := client.read()
		if err != nil {
			return
		}
		switch kind {
		case 3: // every test message has one body frame
			tags[channel]++
			b.publish(client, channel, tags[channel], published[channel])
			continue
		case 8:
			client.frame(8, 0)
			continue
		case 2:
			continue
		}
		method, arguments := binary.BigEndian.Uint32(payload), payload[4:]
		if method == DeclareExchange || method == PublishMessage {
			exchange := string(arguments[3 : 3+arguments[2]])
			b.mu.Lock()
			code := b.refused[refusal{method, exchange}]
			b.mu.Unlock()
			if code != 0 {
				client.method(channel, 20, 40, code, "REFUSED", method)
				continue
			}
			published[channel] = exchange
		}
		client.reply(channel, method)
		if method == 10<<16|50 {
			return
		}
	}
}

type client struct {
	conn   net.Conn
	reader *bufio.Reader
	mu     sync.Mutex
}

func (c *client) read() (kind byte, channel uint16, payload []byte, err error) {
	header := make([]byte, 7)
	if _, err = io.ReadFull(c.reader, header); err != nil {
		return 0, 0, nil, err
	}
	payload = make([]byte, binary.BigEndian.Uint32(header[3:])+1)
	_, err = io.ReadFull(c.reader, payload)
	return header[0], binary.BigEndian.Uint16(header[1:]), payload[:len(payload)-1], err
}

// reply answers the methods that wait for one.
func (c *client) reply(channel uint16, method uint32) {
	class, id := uint16(method>>16), uint16(method)
	switch method {
	case 10<<16 | 11: // connection.start-ok gets connection.tune
		c.method(0, 10, 30, uint16(0), uint32(131072), uint16(0))
	case 10<<16 | 40: // connection.open
		c.method(0, class, id+1, "")
	case 20<<16 | 10: // channel.open
		c.method(channel, class, id+1, uint32(0))
	case 50<<16 | 10: // queue.declare
		c.method(channel, class, id+1, "queue", uint64(0))
	case 10<<16 | 50, 20<<16 | 40, DeclareExchange, 50<<16 | 20, 85<<16 | 10:
		c.method(channel, class, id+1)
	}
}

// method writes numbers and bytes as they are, and strings with their length.
func (c *client) method(channel, class, id uint16, arguments ...any) {
	payload := binary.BigEndian.AppendUint16(binary.BigEndian.AppendUint16(nil, class), id)
	for _, argument := range arguments {
		if text, ok := argument.(string); ok {
			payload = append(append(payload, byte(len(text))), text...)
			continue
		}
		payload, _ = binary.Append(payload, binary.BigEndian, argument)
	}
	c.frame(1, channel, payload)
}

func (c *client) frame(kind byte, channel uint16, parts ...[]byte) {
	var payload []byte
	for _, part := range parts {
		payload = append(payload, part...)
	}
	frame := binary.BigEndian.AppendUint16([]byte{kind}, channel)
	frame = binary.BigEndian.AppendUint32(frame, uint32(len(payload)))
	c.mu.Lock()
	defer c.mu.Unlock()
	_, _ = c.conn.Write(append(append(frame, payload...), 0xCE))
}
