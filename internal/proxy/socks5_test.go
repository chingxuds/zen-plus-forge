package proxy

import (
	"bufio"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/proxy"
)

// TestMixedPortAcceptsSOCKS5AndHTTP verifies that the single listening port
// accepts both a SOCKS5 CONNECT (relayed to a plain-HTTP target) and a normal
// HTTP proxy request. This is the Clash-style mixed-port guarantee.
func TestMixedPortAcceptsSOCKS5AndHTTP(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "hello:"+r.URL.Path)
	}))
	defer target.Close()
	targetAddr := target.Listener.Addr().String()

	p := newTestProxy(t)
	port, err := p.Start()
	if err != nil {
		t.Fatalf("start proxy: %v", err)
	}
	defer p.Stop()
	mixedAddr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))

	// --- SOCKS5 path: use x/net SOCKS5 dialer, then issue an HTTP GET over it.
	socksDialer, err := proxy.SOCKS5("tcp", mixedAddr, nil, proxy.Direct)
	if err != nil {
		t.Fatalf("build socks5 client dialer: %v", err)
	}
	conn, err := socksDialer.Dial("tcp", targetAddr)
	if err != nil {
		t.Fatalf("socks5 dial to target: %v", err)
	}
	// A transparent tunnel keeps the connection open after the response, so
	// bound the read instead of waiting for EOF.
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(conn, "GET /socks5 HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatalf("write request over socks5: %v", err)
	}
	body, err := io.ReadAll(conn)
	_ = conn.Close()
	if err != nil && !strings.Contains(err.Error(), "i/o timeout") {
		t.Fatalf("read response over socks5: %v", err)
	}
	if !strings.Contains(string(body), "hello:/socks5") {
		t.Fatalf("socks5 response = %q, want body containing hello:/socks5", body)
	}

	// --- HTTP path: same port, ordinary absolute-form HTTP proxy request.
	proxyURL, err := url.Parse("http://" + mixedAddr)
	if err != nil {
		t.Fatalf("parse proxy url: %v", err)
	}
	httpClient := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}}
	resp, err := httpClient.Get(target.URL + "/http")
	if err != nil {
		t.Fatalf("http proxy request: %v", err)
	}
	defer resp.Body.Close()
	body, err = io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read http proxy response: %v", err)
	}
	if !strings.Contains(string(body), "hello:/http") {
		t.Fatalf("http response = %q, want body containing hello:/http", body)
	}
}

// realSOCKS5Proxy is a minimal but real SOCKS5 proxy that forwards CONNECT
// requests to their destination, standing in for a Clash mixed-port upstream.
func startRealSOCKS5Proxy(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen socks5 proxy: %v", err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				br := bufio.NewReader(c)
				br.ReadByte() // VER
				n, _ := br.ReadByte()
				io.CopyN(io.Discard, br, int64(n))
				c.Write([]byte{5, 0}) // no auth
				h := make([]byte, 4)
				if _, err := io.ReadFull(br, h); err != nil {
					return
				}
				host, err := readSOCKS5Addr(br, h[3])
				if err != nil {
					return
				}
				var pb [2]byte
				io.ReadFull(br, pb[:])
				target := net.JoinHostPort(host, strconv.Itoa(int(binary.BigEndian.Uint16(pb[:]))))
				up, err := net.Dial("tcp", target)
				if err != nil {
					c.Write([]byte{5, 1, 0, 1, 0, 0, 0, 0, 0, 0})
					return
				}
				defer up.Close()
				c.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
				go io.Copy(up, c)
				io.Copy(c, up)
			}()
		}
	}()
	return ln.Addr().String()
}

// TestSOCKS5EntryThroughUpstream verifies the full chain: a SOCKS5 client hits
// the local mixed port, which chains through a SOCKS5 upstream (like Clash's
// mixed-port) to the destination.
func TestSOCKS5EntryThroughUpstream(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "via-upstream")
	}))
	defer target.Close()

	upstream := startRealSOCKS5Proxy(t)
	t.Setenv(upstreamProxyEnv, "socks5://"+upstream)

	p := newTestProxy(t)
	port, err := p.Start()
	if err != nil {
		t.Fatalf("start proxy: %v", err)
	}
	defer p.Stop()
	mixedAddr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))

	d, err := proxy.SOCKS5("tcp", mixedAddr, nil, proxy.Direct)
	if err != nil {
		t.Fatalf("build socks5 client: %v", err)
	}
	conn, err := d.Dial("tcp", target.Listener.Addr().String())
	if err != nil {
		t.Fatalf("socks5 dial: %v", err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, _ = io.WriteString(conn, "GET / HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n")
	body, err := io.ReadAll(conn)
	if err != nil && !strings.Contains(err.Error(), "i/o timeout") {
		t.Fatalf("read: %v", err)
	}
	if !strings.Contains(string(body), "via-upstream") {
		t.Fatalf("body = %q, want via-upstream", body)
	}
}
