package rfb

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"net"
)

// rfb38CompatConn adapts RFC 6143 §7.1.3 for github.com/kward/go-vnc and buffers
// incoming RFB bytes so small header reads avoid per-field SSH channel read calls.
// Under RFB 3.8 with security type None (1), an RFC-compliant server (such as
// x11vnc) sends a 4-byte SecurityResult (0 = OK) immediately after receiving
// the client's security type byte, whereas go-vnc skips reading SecurityResult
// whenever secType == None. Consuming that 4-byte SecurityResult right after
// forwarding chosenSec==1 keeps both sides synchronized even on unbuffered pipes.
type rfb38CompatConn struct {
	net.Conn
	br        *bufio.Reader
	state     int // 0=init, 1=clientVerSent, 2=passthrough
	is38      bool
	clientBuf []byte
}

func newRFB38CompatConn(c net.Conn) *rfb38CompatConn {
	return &rfb38CompatConn{
		Conn: c,
		br:   bufio.NewReaderSize(c, 64*1024),
	}
}

func (c *rfb38CompatConn) Read(p []byte) (int, error) {
	return c.br.Read(p)
}

func (c *rfb38CompatConn) Write(p []byte) (int, error) {
	if c.state < 2 {
		c.clientBuf = append(c.clientBuf, p...)
		if c.state == 0 && len(c.clientBuf) >= 12 {
			if string(c.clientBuf[:12]) == "RFB 003.008\n" {
				c.is38 = true
				c.state = 1
				c.clientBuf = c.clientBuf[12:]
			} else {
				c.state = 2
				c.clientBuf = nil
			}
			return c.Conn.Write(p)
		}
		if c.state == 1 && len(c.clientBuf) >= 1 {
			chosenSec := c.clientBuf[0]
			c.clientBuf = nil
			c.state = 2
			n, err := c.Conn.Write(p)
			if err != nil {
				return n, err
			}
			if c.is38 && chosenSec == 1 {
				var res uint32
				if err := binary.Read(c.br, binary.BigEndian, &res); err != nil {
					return n, err
				}
				if res != 0 {
					var rlen uint32
					if err := binary.Read(c.br, binary.BigEndian, &rlen); err == nil && rlen > 0 && rlen < 4096 {
						msg := make([]byte, rlen)
						_, _ = io.ReadFull(c.br, msg)
						return n, fmt.Errorf("RFB SecurityResult failed (%d): %s", res, string(msg))
					}
					return n, fmt.Errorf("RFB SecurityResult failed (%d)", res)
				}
			}
			return n, nil
		}
	}
	return c.Conn.Write(p)
}
