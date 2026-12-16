// Package tlscert provides the certificate used when the dashboards are served
// over HTTPS: a user-provided certificate from disk when present and valid,
// otherwise a self-signed one generated in memory on every start. Files on
// disk are only read, never written, to spare the router's flash.
package tlscert

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// File names looked up in the certificate directory.
const (
	CertFile = "cert.pem"
	KeyFile  = "key.pem"
)

// validity of the generated certificate (Apple's maximum for TLS server certs).
const validity = 825 * 24 * time.Hour

// Source tells where the certificate came from.
type Source string

// Certificate sources.
const (
	Generated Source = "generated"
	Provided  Source = "provided"
)

// Info describes the loaded certificate.
type Info struct {
	Source      Source
	Fingerprint string // SHA-256 of the leaf, colon-separated upper-case hex
	NotAfter    time.Time
	Warning     string // set when provided files were ignored
}

// Load returns the provided certificate from dir/cert.pem + dir/key.pem when
// both exist and the certificate has not expired. If neither exists, one is
// missing, or the certificate has expired, a self-signed certificate is
// generated in memory (with a Warning for the last two cases). Unreadable,
// unparseable or mismatched files are an error. now may be nil.
func Load(dir string, now func() time.Time) (tls.Certificate, Info, error) {
	if now == nil {
		now = time.Now
	}
	certPath, keyPath := filepath.Join(dir, CertFile), filepath.Join(dir, KeyFile)
	hasCert, err := exists(certPath)
	if err != nil {
		return tls.Certificate{}, Info{}, err
	}
	hasKey, err := exists(keyPath)
	if err != nil {
		return tls.Certificate{}, Info{}, err
	}

	var warning string
	switch {
	case hasCert && hasKey:
		cert, err := tls.LoadX509KeyPair(certPath, keyPath)
		if err != nil {
			return tls.Certificate{}, Info{}, fmt.Errorf("tls certificate in %s: %w", dir, err)
		}
		leaf := cert.Leaf
		if leaf == nil {
			if leaf, err = x509.ParseCertificate(cert.Certificate[0]); err != nil {
				return tls.Certificate{}, Info{}, fmt.Errorf("tls certificate in %s: %w", dir, err)
			}
		}
		if now().Before(leaf.NotAfter) {
			return cert, info(Provided, leaf), nil
		}
		warning = fmt.Sprintf("provided certificate %s expired on %s, using a generated in-memory certificate", certPath, leaf.NotAfter.Format(time.RFC3339))
	case hasCert:
		warning = fmt.Sprintf("%s found but %s is missing, using a generated in-memory certificate", certPath, KeyFile)
	case hasKey:
		warning = fmt.Sprintf("%s found but %s is missing, using a generated in-memory certificate", keyPath, CertFile)
	}

	cert, leaf, err := generate(now())
	if err != nil {
		return tls.Certificate{}, Info{}, err
	}
	in := info(Generated, leaf)
	in.Warning = warning
	return cert, in, nil
}

// ServerConfig returns the TLS settings for the dashboards server.
func ServerConfig(cert tls.Certificate) *tls.Config {
	return &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{cert},
	}
}

func exists(path string) (bool, error) {
	_, err := os.Stat(path)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, os.ErrNotExist):
		return false, nil
	default:
		return false, err
	}
}

func info(src Source, leaf *x509.Certificate) Info {
	sum := sha256.Sum256(leaf.Raw)
	h := strings.ToUpper(hex.EncodeToString(sum[:]))
	parts := make([]string, 0, len(sum))
	for i := 0; i < len(h); i += 2 {
		parts = append(parts, h[i:i+2])
	}
	return Info{Source: src, Fingerprint: strings.Join(parts, ":"), NotAfter: leaf.NotAfter}
}

// generate creates a self-signed ECDSA P-256 certificate. P-256 keeps key
// generation and handshakes cheap on ARMv5, where RSA keygen takes seconds.
func generate(now time.Time) (tls.Certificate, *x509.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, nil, fmt.Errorf("generate tls key: %w", err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return tls.Certificate{}, nil, fmt.Errorf("generate tls serial: %w", err)
	}
	dns := []string{"localhost"}
	if h, err := os.Hostname(); err == nil && h != "" && h != "localhost" {
		dns = append(dns, h)
	}
	ips := []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback}
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok && !n.IP.IsLoopback() {
				ips = append(ips, n.IP)
			}
		}
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: dns[len(dns)-1], Organization: []string{"mikroarm5-dashboards"}},
		NotBefore:             now.Add(-time.Hour), // tolerate small clock skew
		NotAfter:              now.Add(validity),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              dns,
		IPAddresses:           ips,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, nil, fmt.Errorf("create tls certificate: %w", err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, leaf, nil
}
