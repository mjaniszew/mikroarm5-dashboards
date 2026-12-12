package routeros

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mjaniszew/mikroarm5-dashboards/internal/routeros/fake"
)

// RouterOS www-ssl typically uses a self-signed certificate: an unknown
// authority must be accepted without any extra setting.
func TestHTTPSSelfSignedAccepted(t *testing.T) {
	f := fake.New()
	srv := httptest.NewTLSServer(f) // certificate from an unknown authority
	defer srv.Close()
	if !strings.HasPrefix(srv.URL, "https://") {
		t.Fatal("expected https server")
	}
	c := New(srv.URL+"/rest", f.User, f.Password)
	if _, err := c.Resource(context.Background()); err != nil {
		t.Fatalf("self-signed router rejected: %v", err)
	}
}

func TestVerifyRouterCertRequiresCertificate(t *testing.T) {
	if err := verifyRouterCert(tls.ConnectionState{}); err == nil {
		t.Fatal("connection without a certificate must be rejected")
	}
	cs := tls.ConnectionState{PeerCertificates: []*x509.Certificate{{}}}
	if err := verifyRouterCert(cs); err != nil {
		t.Fatalf("connection with a certificate rejected: %v", err)
	}
}
