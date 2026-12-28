package outbound

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/net/proxy"

	"ministrm/internal/config"
)

// NewTransport constructs an HTTP transport that never implicitly reads env proxy vars.
func NewTransport(cfg config.Config, proxyScoped bool, readTimeout time.Duration) (*http.Transport, error) {
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	tr := &http.Transport{
		Proxy:                 nil,
		DialContext:           dialer.DialContext,
		MaxIdleConns:          128,
		MaxIdleConnsPerHost:   32,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: readTimeout,
	}
	if !proxyScoped || !cfg.SystemProxyEnabled || strings.TrimSpace(cfg.SystemProxy) == "" {
		return tr, nil
	}
	proxyURL, err := config.NormalizeProxyURL(cfg.SystemProxy)
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(proxyURL)
	if err != nil {
		return nil, err
	}
	switch strings.ToLower(u.Scheme) {
	case "http":
		tr.Proxy = http.ProxyURL(u)
	case "socks5":
		var auth *proxy.Auth
		if u.User != nil {
			pw, _ := u.User.Password()
			auth = &proxy.Auth{User: u.User.Username(), Password: pw}
		}
		socksDialer, err := proxy.SOCKS5("tcp", u.Host, auth, dialer)
		if err != nil {
			return nil, fmt.Errorf("configure socks5 proxy: %w", err)
		}
		if cd, ok := socksDialer.(proxy.ContextDialer); ok {
			tr.DialContext = cd.DialContext
		} else {
			tr.DialContext = func(_ context.Context, network, addr string) (net.Conn, error) {
				return socksDialer.Dial(network, addr)
			}
		}
	}
	return tr, nil
}

// NewClient returns an HTTP client with explicit timeout and optional scoped proxy.
func NewClient(cfg config.Config, proxyScoped bool) (*http.Client, error) {
	timeout := cfg.RequestTimeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	tr, err := NewTransport(cfg, proxyScoped, timeout)
	if err != nil {
		return nil, err
	}
	return &http.Client{
		Transport: tr,
		Timeout:   timeout,
	}, nil
}

// NewStreamingClient returns a client suited for long-lived media streams (no total body timeout).
func NewStreamingClient(cfg config.Config, proxyScoped bool) (*http.Client, error) {
	phaseTimeout := cfg.RequestTimeout
	if phaseTimeout <= 0 {
		phaseTimeout = 30 * time.Second
	}
	tr, err := NewTransport(cfg, proxyScoped, phaseTimeout)
	if err != nil {
		return nil, err
	}
	return &http.Client{
		Transport: tr,
		Timeout:   0,
	}, nil
}
