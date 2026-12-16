package proxy

// SOCKS5 support for the zen-forge mixed listening port.
//
// The same TCP port accepts both HTTP/HTTPS proxy requests and SOCKS5
// connections (like Clash's mixed-port). A mixedListener peeks the first byte
// of every accepted connection: 0x05 means SOCKS5, anything else is handed to
// net/http unchanged. SOCKS5 CONNECT requests are translated into the exact
// same path HTTP CONNECT uses (serveConnected), so filtering, MITM, TLS/h2
// fingerprint mirroring and the upstream chain all apply identically.

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/irbis-sh/zen-desktop/internal/process"
	"github.com/irbis-sh/zen-desktop/internal/redacted"
)

const (
	socks5Version = 0x05

	socks5AuthNoAuth   = 0x00
	socks5AuthUserPass = 0x02

	socks5CmdConnect  = 0x01
	socks5CmdBind     = 0x02
	socks5CmdUDPAssoc = 0x03

	socks5AtypIPv4   = 0x01
	socks5AtypDomain = 0x03
	socks5AtypIPv6   = 0x04

	socks5PeekTimeout = 10 * time.Second
)

// connectOKLine is the HTTP CONNECT success line emitted by serveConnected.
// socks5ReplyConn recognises it and substitutes a SOCKS5 success reply.
var connectOKLine = []byte("HTTP/1.1 200 OK\r\n\r\n")

// mixedListener wraps a TCP listener and routes SOCKS5 connections to a
// dedicated handler while passing everything else to the HTTP server.
type mixedListener struct {
	net.Listener
	proxy *Proxy
}

func newMixedListener(l net.Listener, p *Proxy) *mixedListener {
	return &mixedListener{Listener: l, proxy: p}
}

func (l *mixedListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}

		_ = conn.SetReadDeadline(time.Now().Add(socks5PeekTimeout))
		var first [1]byte
		n, err := io.ReadFull(conn, first[:])
		_ = conn.SetReadDeadline(time.Time{})
		if err != nil || n == 0 {
			_ = conn.Close()
			continue
		}

		// Replay the sniffed byte in both branches so no protocol loses data.
		sniffed := &sniffConn{Conn: conn, prefix: []byte{first[0]}}
		if first[0] == socks5Version {
			go l.proxy.handleSOCKS5(sniffed)
			continue
		}
		return sniffed, nil
	}
}

// sniffConn replays bytes already consumed during protocol sniffing before
// delegating to the underlying connection.
type sniffConn struct {
	net.Conn
	prefix []byte
}

func (c *sniffConn) Read(b []byte) (int, error) {
	if len(c.prefix) > 0 {
		n := copy(b, c.prefix)
		c.prefix = c.prefix[n:]
		return n, nil
	}
	return c.Conn.Read(b)
}

// handleSOCKS5 performs the SOCKS5 greeting/subnegotiation and dispatches the
// requested command.
func (p *Proxy) handleSOCKS5(conn net.Conn) {
	defer conn.Close()

	br := bufio.NewReader(conn)
	ver, err := br.ReadByte()
	if err != nil || ver != socks5Version {
		return
	}
	nMethods, err := br.ReadByte()
	if err != nil {
		return
	}
	methods := make([]byte, nMethods)
	if _, err := io.ReadFull(br, methods); err != nil {
		return
	}

	var method byte = socks5AuthNoAuth
	if !containsByte(methods, socks5AuthNoAuth) {
		if containsByte(methods, socks5AuthUserPass) {
			method = socks5AuthUserPass
		} else {
			_, _ = conn.Write([]byte{socks5Version, 0xff})
			return
		}
	}
	if _, err := conn.Write([]byte{socks5Version, method}); err != nil {
		return
	}
	if method == socks5AuthUserPass {
		// RFC 1929 user/pass subnegotiation. Credentials are read but not
		// verified: this is a local mixed port, not an authenticated ingress.
		uv, err := br.ReadByte()
		if err != nil || uv != 0x01 {
			return
		}
		uLen, err := br.ReadByte()
		if err != nil {
			return
		}
		if err := discardN(br, int(uLen)); err != nil {
			return
		}
		pLen, err := br.ReadByte()
		if err != nil {
			return
		}
		if err := discardN(br, int(pLen)); err != nil {
			return
		}
		if _, err := conn.Write([]byte{0x01, 0x00}); err != nil {
			return
		}
	}

	// Request: VER CMD RSV ATYP DST.ADDR DST.PORT
	header := make([]byte, 4)
	if _, err := io.ReadFull(br, header); err != nil {
		return
	}
	if header[0] != socks5Version {
		return
	}
	cmd := header[1]

	host, err := readSOCKS5Addr(br, header[3])
	if err != nil {
		return
	}
	var portBytes [2]byte
	if _, err := io.ReadFull(br, portBytes[:]); err != nil {
		return
	}
	port := int(binary.BigEndian.Uint16(portBytes[:]))
	hostPort := net.JoinHostPort(host, strconv.Itoa(port))

	switch cmd {
	case socks5CmdConnect:
		p.handleSOCKS5Connect(conn, br, hostPort)
	case socks5CmdUDPAssoc:
		p.handleSOCKS5UDPAssoc(conn)
	case socks5CmdBind:
		writeSOCKS5Reply(conn, 0x07) // Command not supported
	default:
		writeSOCKS5Reply(conn, 0x08) // Address type not supported
	}
}

// handleSOCKS5Connect maps a SOCKS5 CONNECT onto the HTTP CONNECT pipeline so
// the full filter/MITM/upstream-chain stack is reused.
func (p *Proxy) handleSOCKS5Connect(conn net.Conn, br *bufio.Reader, hostPort string) {
	// Bridge any bytes the bufio.Reader buffered past the handshake back into
	// the connection stream before handing it to serveConnected.
	stream := &sniffConn{Conn: conn, prefix: bufferedBytes(br)}

	processInfo, err := process.FindByConn(stream)
	if err != nil {
		log.Printf("socks5: identifying process for %s: %v", redacted.Redacted(hostPort), err)
	}
	shouldProxy := true
	if p.shouldProxy != nil && processInfo.PID != 0 {
		shouldProxy = p.shouldProxy(processInfo.ExecutablePath)
	}

	req := (&http.Request{
		Method: http.MethodConnect,
		Host:   hostPort,
		URL:    &url.URL{Host: hostPort},
		Header: make(http.Header),
	}).WithContext(context.Background())

	// socks5ReplyConn converts the HTTP 200 CONNECT reply into a SOCKS5 success
	// reply, then runs the normal CONNECT pipeline unchanged.
	reply := &socks5ReplyConn{Conn: stream}
	p.serveConnected(reply, req, processInfo, shouldProxy, true)
}

// socks5ReplyConn converts the first HTTP 200 CONNECT reply into a SOCKS5
// success reply, then passes everything through untouched.
type socks5ReplyConn struct {
	net.Conn
	replied bool
}

func (c *socks5ReplyConn) Write(b []byte) (int, error) {
	if !c.replied && len(b) == len(connectOKLine) && string(b) == string(connectOKLine) {
		c.replied = true
		_, err := c.Conn.Write([]byte{socks5Version, 0x00, 0x00, socks5AtypIPv4, 0, 0, 0, 0, 0, 0})
		return len(b), err
	}
	return c.Conn.Write(b)
}

func (p *Proxy) handleSOCKS5UDPAssoc(conn net.Conn) {
	if err := p.serveUDPAssociate(conn); err != nil {
		log.Printf("socks5 UDP ASSOCIATE failed: %v", err)
		writeSOCKS5Reply(conn, 0x01)
	}
}

func writeSOCKS5Reply(conn net.Conn, rep byte) {
	_, _ = conn.Write([]byte{socks5Version, rep, 0x00, socks5AtypIPv4, 0, 0, 0, 0, 0, 0})
}

func readSOCKS5Addr(br *bufio.Reader, atyp byte) (string, error) {
	switch atyp {
	case socks5AtypIPv4:
		var ip [4]byte
		if _, err := io.ReadFull(br, ip[:]); err != nil {
			return "", err
		}
		return net.IP(ip[:]).String(), nil
	case socks5AtypIPv6:
		var ip [16]byte
		if _, err := io.ReadFull(br, ip[:]); err != nil {
			return "", err
		}
		return net.IP(ip[:]).String(), nil
	case socks5AtypDomain:
		length, err := br.ReadByte()
		if err != nil {
			return "", err
		}
		buf := make([]byte, length)
		if _, err := io.ReadFull(br, buf); err != nil {
			return "", err
		}
		return string(buf), nil
	default:
		return "", fmt.Errorf("unsupported address type 0x%x", atyp)
	}
}

func containsByte(haystack []byte, needle byte) bool {
	for _, b := range haystack {
		if b == needle {
			return true
		}
	}
	return false
}

func discardN(r io.Reader, n int) error {
	_, err := io.CopyN(io.Discard, r, int64(n))
	return err
}

// bufferedBytes returns and clears any bytes currently buffered in br.
func bufferedBytes(br *bufio.Reader) []byte {
	n := br.Buffered()
	if n == 0 {
		return nil
	}
	buf, err := br.Peek(n)
	if err != nil {
		return nil
	}
	out := append([]byte(nil), buf...)
	_, _ = br.Discard(n)
	return out
}
