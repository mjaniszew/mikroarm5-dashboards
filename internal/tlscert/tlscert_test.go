package tlscert

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

func clock() time.Time { return t0 }

// writeUserCert writes a cert/key pair that mimics one provided by the user.
func writeUserCert(t *testing.T, dir string, notAfter time.Time) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(42),
		Subject:      pkix.Name{CommonName: "router.lan", Organization: []string{"user"}},
		NotBefore:    t0.Add(-24 * time.Hour),
		NotAfter:     notAfter,
		DNSNames:     []string{"router.lan"},
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kder, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, CertFile), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, KeyFile), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder}), 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(der)
	return sum[:]
}

func fingerprint(b []byte) string {
	h := strings.ToUpper(hex.EncodeToString(b))
	parts := make([]string, 0, len(b))
	for i := 0; i < len(h); i += 2 {
		parts = append(parts, h[i:i+2])
	}
	return strings.Join(parts, ":")
}

func snapshot(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		out[e.Name()] = b
	}
	return out
}

func TestGeneratedWhenNoFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tls")
	cert, info, err := Load(dir, clock)
	if err != nil {
		t.Fatal(err)
	}
	if info.Source != Generated || info.Warning != "" {
		t.Fatalf("info=%+v", info)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("dir must not be created, stat err=%v", err)
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	pub, ok := leaf.PublicKey.(*ecdsa.PublicKey)
	if !ok || pub.Curve != elliptic.P256() {
		t.Fatalf("want ECDSA P-256, got %T", leaf.PublicKey)
	}
	if err := leaf.CheckSignature(leaf.SignatureAlgorithm, leaf.RawTBSCertificate, leaf.Signature); err != nil ||
		!bytes.Equal(leaf.RawIssuer, leaf.RawSubject) {
		t.Fatalf("not self-signed: %v", err)
	}
	if leaf.IsCA {
		t.Fatal("generated cert must not be a CA")
	}
	if !slices.Contains(leaf.ExtKeyUsage, x509.ExtKeyUsageServerAuth) {
		t.Fatal("missing ServerAuth EKU")
	}
	host, _ := os.Hostname()
	for _, n := range []string{"localhost", host} {
		if n != "" && !slices.Contains(leaf.DNSNames, n) {
			t.Errorf("SAN missing %q: %v", n, leaf.DNSNames)
		}
	}
	if !slices.ContainsFunc(leaf.IPAddresses, func(ip net.IP) bool { return ip.Equal(net.IPv4(127, 0, 0, 1)) }) {
		t.Errorf("SAN missing 127.0.0.1: %v", leaf.IPAddresses)
	}
	if want := t0.Add(825 * 24 * time.Hour); leaf.NotAfter.Sub(want).Abs() > time.Minute || !info.NotAfter.Equal(leaf.NotAfter) {
		t.Errorf("NotAfter=%v info=%v want≈%v", leaf.NotAfter, info.NotAfter, want)
	}
	if !leaf.NotBefore.Before(t0) {
		t.Errorf("NotBefore=%v should be before now", leaf.NotBefore)
	}
	sum := sha256.Sum256(cert.Certificate[0])
	if info.Fingerprint != fingerprint(sum[:]) {
		t.Errorf("fingerprint %q", info.Fingerprint)
	}
}

func TestGeneratedEachCall(t *testing.T) {
	dir := t.TempDir()
	_, a, err := Load(dir, clock)
	if err != nil {
		t.Fatal(err)
	}
	_, b, err := Load(dir, clock)
	if err != nil {
		t.Fatal(err)
	}
	if a.Fingerprint == b.Fingerprint {
		t.Fatal("in-memory cert should be new on every start")
	}
	if len(snapshot(t, dir)) != 0 {
		t.Fatal("files written")
	}
}

func TestProvidedCertUsedAndUntouched(t *testing.T) {
	dir := t.TempDir()
	want := writeUserCert(t, dir, t0.Add(365*24*time.Hour))
	before := snapshot(t, dir)
	cert, info, err := Load(dir, clock)
	if err != nil {
		t.Fatal(err)
	}
	if info.Source != Provided || info.Warning != "" || info.Fingerprint != fingerprint(want) {
		t.Fatalf("info=%+v", info)
	}
	sum := sha256.Sum256(cert.Certificate[0])
	if !bytes.Equal(sum[:], want) {
		t.Fatal("served cert is not the provided one")
	}
	if after := snapshot(t, dir); len(after) != len(before) || !bytes.Equal(after[CertFile], before[CertFile]) || !bytes.Equal(after[KeyFile], before[KeyFile]) {
		t.Fatal("provided files modified")
	}
}

func TestExpiredProvidedFallsBack(t *testing.T) {
	dir := t.TempDir()
	user := writeUserCert(t, dir, t0.Add(-time.Hour))
	before := snapshot(t, dir)
	_, info, err := Load(dir, clock)
	if err != nil {
		t.Fatal(err)
	}
	if info.Source != Generated || info.Fingerprint == fingerprint(user) || !strings.Contains(info.Warning, "expired") {
		t.Fatalf("info=%+v", info)
	}
	after := snapshot(t, dir)
	if !bytes.Equal(after[CertFile], before[CertFile]) || !bytes.Equal(after[KeyFile], before[KeyFile]) || len(after) != 2 {
		t.Fatal("provided files modified")
	}
}

func TestOnlyOneFileFallsBack(t *testing.T) {
	for _, keep := range []string{CertFile, KeyFile} {
		t.Run(keep, func(t *testing.T) {
			dir := t.TempDir()
			writeUserCert(t, dir, t0.Add(time.Hour))
			other := CertFile
			if keep == CertFile {
				other = KeyFile
			}
			if err := os.Remove(filepath.Join(dir, other)); err != nil {
				t.Fatal(err)
			}
			_, info, err := Load(dir, clock)
			if err != nil {
				t.Fatal(err)
			}
			if info.Source != Generated || !strings.Contains(info.Warning, other) {
				t.Fatalf("info=%+v", info)
			}
			if _, err := os.Stat(filepath.Join(dir, other)); !os.IsNotExist(err) {
				t.Fatal("missing file was recreated")
			}
		})
	}
}

func TestBrokenProvidedIsError(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{CertFile, KeyFile} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("garbage"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := Load(dir, clock); err == nil {
		t.Fatal("want error for unparseable files")
	}
	// Mismatched pair: cert from one key, key from another.
	d2 := t.TempDir()
	writeUserCert(t, d2, t0.Add(time.Hour))
	cert, _ := os.ReadFile(filepath.Join(d2, CertFile))
	writeUserCert(t, d2, t0.Add(time.Hour))
	if err := os.WriteFile(filepath.Join(d2, CertFile), cert, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Load(d2, clock); err == nil {
		t.Fatal("want error for mismatched pair")
	}
}

func TestHandshake(t *testing.T) {
	cert, info, err := Load(t.TempDir(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "ok")
	}))
	srv.TLS = ServerConfig(cert)
	srv.StartTLS()
	defer srv.Close()

	leaf, _ := x509.ParseCertificate(cert.Certificate[0])
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	c := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: "localhost"}}}
	resp, err := c.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.TLS == nil || resp.TLS.Version < tls.VersionTLS12 {
		t.Fatalf("tls state %+v", resp.TLS)
	}
	sum := sha256.Sum256(resp.TLS.PeerCertificates[0].Raw)
	if fingerprint(sum[:]) != info.Fingerprint {
		t.Fatal("served cert differs")
	}
	// TLS 1.1 must be refused.
	old := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: "localhost", MaxVersion: tls.VersionTLS11}}}
	if _, err := old.Get(srv.URL); err == nil {
		t.Fatal("TLS 1.1 accepted")
	}
}
