package mqtttls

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
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestIsTLSScheme(t *testing.T) {
	cases := []struct {
		broker string
		want   bool
	}{
		{"tcp://127.0.0.1:1883", false},
		{"ws://127.0.0.1:8083/mqtt", false},
		{"", false},
		{"tls://broker.example.com:8883", true},
		{"TLS://broker.example.com:8883", true},
		{"ssl://broker.example.com:8883", true},
		{"tcps://broker.example.com:8883", true},
		{"wss://broker.example.com:8084/mqtt", true},
		{"  tls://127.0.0.1:8883  ", true},
	}
	for _, tc := range cases {
		if got := IsTLSScheme(tc.broker); got != tc.want {
			t.Errorf("IsTLSScheme(%q) = %v, want %v", tc.broker, got, tc.want)
		}
	}
}

func TestBuildTLSConfigNonTLSReturnsNil(t *testing.T) {
	cfg, err := BuildTLSConfig("tcp://127.0.0.1:1883", Config{CACert: "/nonexistent/ca.pem"})
	if err != nil {
		t.Fatalf("expected nil error for tcp:// broker, got %v", err)
	}
	if cfg != nil {
		t.Fatalf("expected nil *tls.Config for tcp:// broker, got %+v", cfg)
	}
}

func TestValidateAndBuildMTLS(t *testing.T) {
	caCert, caKey, caPEM := generateCA(t)
	serverCertPEM, serverKeyPEM := generateLeaf(t, caCert, caKey, true)
	clientCertPEM, clientKeyPEM := generateLeaf(t, caCert, caKey, false)

	// Mismatched client cert/key must fail even for non-TLS schemes.
	if err := Validate("tcp://127.0.0.1:1883", Config{ClientCert: string(clientCertPEM)}); err == nil {
		t.Fatal("expected error when clientCert provided without clientKey")
	}
	if err := Validate("tls://127.0.0.1:8883", Config{ClientKey: string(clientKeyPEM)}); err == nil {
		t.Fatal("expected error when clientKey provided without clientCert")
	}
	if _, err := BuildTLSConfig("tls://127.0.0.1:8883", Config{CACert: "-----BEGIN CERTIFICATE-----\ninvalid\n-----END CERTIFICATE-----"}); err == nil {
		t.Fatal("expected error for invalid CA PEM")
	}

	// File-path loading
	tmpDir := t.TempDir()
	caFile := filepath.Join(tmpDir, "ca.pem")
	clientCertFile := filepath.Join(tmpDir, "client.pem")
	clientKeyFile := filepath.Join(tmpDir, "client.key")
	if err := os.WriteFile(caFile, caPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(clientCertFile, clientCertPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(clientKeyFile, clientKeyPEM, 0o600); err != nil {
		t.Fatal(err)
	}

	serverPair, err := tls.X509KeyPair(serverCertPEM, serverKeyPEM)
	if err != nil {
		t.Fatal(err)
	}
	caPool := x509.NewCertPool()
	if !caPool.AppendCertsFromPEM(caPEM) {
		t.Fatal("failed to append CA PEM")
	}
	srvTLS := &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{serverPair},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    caPool,
	}

	runHandshake := func(name string, cfg Config) {
		t.Run(name, func(t *testing.T) {
			clientTLS, err := BuildTLSConfig("tls://127.0.0.1:8883", cfg)
			if err != nil {
				t.Fatalf("BuildTLSConfig failed: %v", err)
			}
			if clientTLS == nil || clientTLS.MinVersion != tls.VersionTLS12 {
				t.Fatalf("unexpected tls config: %+v", clientTLS)
			}
			ln, err := tls.Listen("tcp", "127.0.0.1:0", srvTLS)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = ln.Close() }()

			done := make(chan error, 1)
			go func() {
				conn, err := ln.Accept()
				if err != nil {
					done <- err
					return
				}
				defer func() { _ = conn.Close() }()
				done <- conn.(*tls.Conn).Handshake()
			}()

			conn, err := tls.Dial("tcp", ln.Addr().String(), clientTLS)
			if err != nil {
				t.Fatalf("mTLS dial failed: %v", err)
			}
			_ = conn.Close()
			if err := <-done; err != nil {
				t.Fatalf("server mTLS handshake failed: %v", err)
			}
		})
	}

	runHandshake("file paths", Config{
		CACert:     caFile,
		ClientCert: clientCertFile,
		ClientKey:  clientKeyFile,
	})
	runHandshake("inline PEM", Config{
		CACert:     string(caPEM),
		ClientCert: string(clientCertPEM),
		ClientKey:  string(clientKeyPEM),
	})
	escapedCA := strings.ReplaceAll(strings.TrimSpace(string(caPEM)), "\n", `\n`)
	escapedCert := strings.ReplaceAll(strings.TrimSpace(string(clientCertPEM)), "\n", `\n`)
	escapedKey := strings.ReplaceAll(strings.TrimSpace(string(clientKeyPEM)), "\n", `\n`)
	runHandshake("inline escaped PEM", Config{
		CACert:     escapedCA,
		ClientCert: escapedCert,
		ClientKey:  escapedKey,
	})
}

func generateCA(t *testing.T) (*x509.Certificate, *ecdsa.PrivateKey, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert, key, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func generateLeaf(t *testing.T, caCert *x509.Certificate, caKey *ecdsa.PrivateKey, isServer bool) ([]byte, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial := big.NewInt(2)
	extUsage := []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	if isServer {
		serial = big.NewInt(3)
		extUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  extUsage,
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	return certPEM, keyPEM
}
