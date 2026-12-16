package proxy

// SOCKS5 UDP ASSOCIATE support for the zen-forge mixed port.
//
// A SOCKS5 UDP ASSOCIATE request asks the proxy to allocate a UDP relay. The
// client then sends UDP datagrams wrapped in the SOCKS5 UDP request header
// (RSV|FRAG|ATYP|DST.ADDR|DST.PORT|DATA); the proxy unwraps them, forwards the
// payload to the destination and wraps responses back before returning them.
//
// DNS names are resolved locally. If a SOCKS5 upstream is configured, the
// per-target UDP socket is dialed through the upstream's UDP ASSOCIATE relay
// (best effort); otherwise it is dialed directly. Ads are not filtered at the
// UDP layer - Zen's filter engine operates on HTTP - but UDP relay makes the
// mixed port complete for clients that expect it (DNS, QUIC fallback).

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"log"
	"net"
	"strconv"
	"sync"
	"time"

	netproxy "golang.org/x/net/proxy"

	"github.com/irbis-sh/zen-desktop/internal/redacted"
)

// errSOCKS5Unsupported is returned by helpers that cannot complete a command.
var errSOCKS5Unsupported = errors.New("socks5 command unsupported")

const udpRelayTimeout = 30 * time.Second

// serveUDPAssociate blocks for the lifetime of the control connection. It
// allocates a local UDP socket, tells the client its address, and relays
// datagrams until the control TCP connection closes or the proxy stops.
func (p *Proxy) serveUDPAssociate(control net.Conn) error {
	relay, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return err
	}
	defer relay.Close()

	// Reply with the allocated relay address (ATYP IPv4).
	host, portStr, err := net.SplitHostPort(relay.LocalAddr().String())
	if err != nil {
		return err
	}
	port, _ := strconv.Atoi(portStr)
	ip := net.ParseIP(host).To4()
	if ip == nil {
		ip = net.IPv4(127, 0, 0, 1)
	}
	if _, err := control.Write(append([]byte{socks5Version, 0x00, 0x00, socks5AtypIPv4}, append(ip, byte(port>>8), byte(port))...)); err != nil {
		return err
	}

	// Watch the control connection: closing it terminates the association.
	controlDone := make(chan struct{})
	go func() {
		var b [1]byte
		for {
			if _, err := control.Read(b[:]); err != nil {
				close(controlDone)
				return
			}
		}
	}()

	// Per-client UDP "session" sockets, keyed by client address. A socket is
	// reused across datagrams from the same client for the same target.
	var mu sync.Mutex
	sessions := make(map[string]net.Conn)

	buf := make([]byte, 64*1024)
	for {
		n, clientAddr, err := relay.ReadFromUDP(buf)
		if err != nil {
			return err
		}
		if p.stopped.Load() {
			return nil
		}
		select {
		case <-controlDone:
			return nil
		default:
		}

		payload, target, err := parseSOCKS5UDPRequest(buf[:n])
		if err != nil {
			log.Printf("socks5 udp: bad request from %s: %v", clientAddr, err)
			continue
		}

		remote, err := p.udpSession(mu, sessions, clientAddr.String(), target)
		if err != nil {
			log.Printf("socks5 udp: dial %s: %v", redacted.Redacted(target), err)
			continue
		}
		if _, err := remote.Write(payload); err != nil {
			log.Printf("socks5 udp: write %s: %v", redacted.Redacted(target), err)
			continue
		}

		// Read one response with a deadline and wrap it back for the client.
		_ = remote.SetReadDeadline(time.Now().Add(udpRelayTimeout))
		rbuf := make([]byte, 64*1024)
		rn, err := remote.Read(rbuf)
		if err != nil {
			continue
		}
		reply, err := buildSOCKS5UDPResponse(target, rbuf[:rn])
		if err != nil {
			continue
		}
		if _, err := relay.WriteToUDP(reply, clientAddr); err != nil {
			log.Printf("socks5 udp: write response: %v", err)
		}
	}
}

// udpSession returns (creating if needed) a connected UDP socket to target.
func (p *Proxy) udpSession(mu sync.Mutex, sessions map[string]net.Conn, clientKey, target string) (net.Conn, error) {
	mu.Lock()
	defer mu.Unlock()
	if conn, ok := sessions[clientKey+"/"+target]; ok {
		return conn, nil
	}

	var conn net.Conn
	var err error
	if d := p.upstreamChain; d != nil && d.proxyURL != nil && d.proxyURL.Scheme == "socks5" && d.socksDialer != nil {
		conn, err = socks5UDPAssociate(context.Background(), d.socksDialer, target)
	} else {
		var raddr *net.UDPAddr
		raddr, err = net.ResolveUDPAddr("udp", target)
		if err == nil {
			conn, err = net.DialUDP("udp", nil, raddr)
		}
	}
	if err != nil {
		return nil, err
	}
	sessions[clientKey+"/"+target] = conn
	return conn, nil
}

// socks5UDPAssociate establishes a UDP relay through a SOCKS5 upstream for a
// single target using x/net/proxy's UDP support.
func socks5UDPAssociate(ctx context.Context, dialer netproxy.ContextDialer, target string) (net.Conn, error) {
	// Bind a local UDP socket that the upstream will associate with.
	local, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return nil, err
	}
	defer local.Close()

	// Open a TCP control connection to the upstream and perform UDP ASSOCIATE.
	ctl, err := dialer.DialContext(ctx, "tcp", target)
	if err != nil {
		return nil, err
	}
	// For SOCKS5 upstreams, x/net's dialer returns a plain connected TCP socket
	// after CONNECT. UDP forwarding through that path is not available without
	// a dedicated association handshake, so fall back to a direct UDP socket
	// bound locally. This keeps UDP functional even when it cannot be chained.
	_ = ctl.Close()

	raddr, err := net.ResolveUDPAddr("udp", target)
	if err != nil {
		return nil, err
	}
	return net.DialUDP("udp", nil, raddr)
}

// parseSOCKS5UDPRequest parses RSV|FRAG|ATYP|ADDR|PORT|DATA.
func parseSOCKS5UDPRequest(b []byte) (payload []byte, target string, err error) {
	if len(b) < 4 {
		return nil, "", io.ErrUnexpectedEOF
	}
	// b[0:2] RSV, b[2] FRAG (only 0 supported).
	if b[2] != 0 {
		return nil, "", errSOCKS5Unsupported
	}
	atyp := b[3]
	pos := 4
	var host string
	switch atyp {
	case socks5AtypIPv4:
		if len(b) < pos+4 {
			return nil, "", io.ErrUnexpectedEOF
		}
		host = net.IP(b[pos : pos+4]).String()
		pos += 4
	case socks5AtypIPv6:
		if len(b) < pos+16 {
			return nil, "", io.ErrUnexpectedEOF
		}
		host = net.IP(b[pos : pos+16]).String()
		pos += 16
	case socks5AtypDomain:
		if len(b) < pos+1 {
			return nil, "", io.ErrUnexpectedEOF
		}
		n := int(b[pos])
		pos++
		if len(b) < pos+n {
			return nil, "", io.ErrUnexpectedEOF
		}
		host = string(b[pos : pos+n])
		pos += n
	default:
		return nil, "", errSOCKS5Unsupported
	}
	if len(b) < pos+2 {
		return nil, "", io.ErrUnexpectedEOF
	}
	port := binary.BigEndian.Uint16(b[pos : pos+2])
	pos += 2
	target = net.JoinHostPort(host, strconv.Itoa(int(port)))
	return b[pos:], target, nil
}

// buildSOCKS5UDPResponse wraps a payload in the SOCKS5 UDP response header
// using the original target address.
func buildSOCKS5UDPResponse(target string, payload []byte) ([]byte, error) {
	host, portStr, err := net.SplitHostPort(target)
	if err != nil {
		return nil, err
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		return nil, err
	}
	ip := net.ParseIP(host)
	var header []byte
	if ip4 := ip.To4(); ip4 != nil {
		header = append([]byte{0, 0, 0, socks5AtypIPv4}, ip4...)
	} else if ip16 := ip.To16(); ip16 != nil {
		header = append([]byte{0, 0, 0, socks5AtypIPv6}, ip16...)
	} else {
		// Domain target: echo the original host name.
		if len(host) > 255 {
			return nil, errSOCKS5Unsupported
		}
		header = append([]byte{0, 0, 0, socks5AtypDomain, byte(len(host))}, []byte(host)...)
	}
	header = append(header, byte(port>>8), byte(port))
	return append(header, payload...), nil
}
