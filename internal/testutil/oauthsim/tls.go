package oauthsim

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"sync"
	"time"
)

// TLSHosts are the names the simulators' server certificate is valid for, besides the loopback
// addresses. A test that routes public-looking names to a loopback simulator picks them from here.
var TLSHosts = []string{
	"localhost",
	"example.com", "*.example.com",
	"example.org", "*.example.org",
	"example.net", "*.example.net",
}

type authority struct {
	pem    []byte
	pool   *x509.CertPool
	server tls.Certificate
}

var testAuthority = sync.OnceValue(func() authority {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	now := time.Now()
	root := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "oauthsim test root"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	rootDER, err := x509.CreateCertificate(rand.Reader, root, root, &key.PublicKey, key)
	if err != nil {
		panic(err)
	}
	root, err = x509.ParseCertificate(rootDER)
	if err != nil {
		panic(err)
	}

	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "oauthsim test server"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     TLSHosts,
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, root, &leafKey.PublicKey, key)
	if err != nil {
		panic(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(root)
	return authority{
		pem:    pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: rootDER}),
		pool:   pool,
		server: tls.Certificate{Certificate: [][]byte{leafDER, rootDER}, PrivateKey: leafKey},
	}
})

// CertificateAuthorityPEM is the PEM of the root that signs every simulator's TLS certificate, as
// an operator's ca_file would hold it. The root is not in any system pool.
func CertificateAuthorityPEM() []byte { return testAuthority().pem }

// RootCAs is a pool holding only the simulators' root.
func RootCAs() *x509.CertPool { return testAuthority().pool }

// ServerTLSConfig is the TLS configuration a simulator serves with: one certificate for the
// loopback addresses and TLSHosts, signed by the simulators' root.
func ServerTLSConfig() *tls.Config {
	return &tls.Config{Certificates: []tls.Certificate{testAuthority().server}}
}

func clientTLS() *tls.Config { return &tls.Config{RootCAs: RootCAs()} }
