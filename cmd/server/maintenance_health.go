package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/starprince1234/Nebula-api/internal/infrastructure/labtls"
)

func openMaintenanceListener(server *http.Server, dir, origin string) (net.Listener, tls.Certificate, error) {
	if server.Addr == "" {
		return nil, tls.Certificate{}, errors.New("LAB_MAINTENANCE_TLS_ADDR is required for configured maintenance HTTPS")
	}
	if _, err := maintenanceOrigin(origin); err != nil {
		return nil, tls.Certificate{}, err
	}
	cert, err := labtls.LoadOrCreate(dir, origin)
	if err != nil {
		return nil, tls.Certificate{}, err
	}
	listener, err := net.Listen("tcp", server.Addr)
	if err != nil {
		return nil, tls.Certificate{}, err
	}
	server.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}}
	return listener, cert, nil
}

func maintenanceOrigin(origin string) (*url.URL, error) {
	parsed, err := url.ParseRequestURI(origin)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil ||
		(parsed.Path != "" && parsed.Path != "/") || parsed.ForceQuery || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, errors.New("LAB_MAINTENANCE_TLS_ORIGIN must be an HTTPS origin")
	}
	return parsed, nil
}

func localListenTarget(address string) (string, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil || port == "" {
		return "", errors.New("invalid local health probe listen address")
	}
	switch host {
	case "", "0.0.0.0":
		host = "127.0.0.1"
	case "::":
		host = "::1"
	}
	return net.JoinHostPort(host, port), nil
}

func checkMaintenanceEndpoint() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
	defer cancel()
	addr := os.Getenv("HTTP_ADDRESS")
	if addr == "" {
		addr = ":8080"
	}
	target, err := localListenTarget(addr)
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+target+"/health/ready", nil)
	if err != nil {
		return err
	}
	client := &http.Client{
		Transport:     &http.Transport{},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	defer client.CloseIdleConnections()
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("backend readiness returned HTTP %d", response.StatusCode)
	}

	origin := os.Getenv("LAB_MAINTENANCE_TLS_ORIGIN")
	public, err := maintenanceOrigin(origin)
	if err != nil {
		return err
	}
	cert, err := labtls.Load(os.Getenv("LAB_MAINTENANCE_TLS_DIR"), origin)
	if err != nil {
		return err
	}
	target, err = localListenTarget(os.Getenv("LAB_MAINTENANCE_TLS_ADDR"))
	if err != nil {
		return err
	}
	roots := x509.NewCertPool()
	roots.AddCert(cert.Leaf)
	dialer := &tls.Dialer{Config: &tls.Config{
		MinVersion: tls.VersionTLS12, RootCAs: roots, ServerName: public.Hostname(),
	}}
	connection, err := dialer.DialContext(ctx, "tcp", target)
	if err != nil {
		return err
	}
	return connection.Close()
}
