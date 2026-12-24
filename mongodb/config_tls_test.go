package mongodb

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// testPEMPair returns a self-signed certificate and its private key, PEM-encoded.
func testPEMPair(t *testing.T, cn string) (certPEM, keyPEM string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}))
}

func TestClientOptionsClientCertificate(t *testing.T) {
	caPEM, _ := testPEMPair(t, "ca")
	certPEM, keyPEM := testPEMPair(t, "client")

	c := &ClientConfig{Host: "h", Port: "27017", Certificate: caPEM, ClientCertificate: certPEM, ClientKey: keyPEM,
		AuthMechanism: "MONGODB-X509", DB: "$external"}
	opts, err := c.clientOptions()
	if err != nil {
		t.Fatalf("clientOptions: %v", err)
	}
	if opts.TLSConfig == nil || len(opts.TLSConfig.Certificates) != 1 || opts.TLSConfig.RootCAs == nil {
		t.Fatalf("expected a TLS config with the client certificate and CA, got %+v", opts.TLSConfig)
	}
	if opts.TLSConfig.InsecureSkipVerify {
		t.Error("InsecureSkipVerify must stay false")
	}
}

func TestClientOptionsClientCertificateErrors(t *testing.T) {
	certPEM, keyPEM := testPEMPair(t, "client")
	_, otherKey := testPEMPair(t, "other")
	cases := map[string]ClientConfig{
		"certificate without key": {ClientCertificate: certPEM},
		"key without certificate": {ClientKey: keyPEM},
		"mismatched key":          {ClientCertificate: certPEM, ClientKey: otherKey},
		"invalid CA":              {Certificate: "not a pem"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			c.Host, c.Port = "h", "27017"
			_, err := c.clientOptions()
			if err == nil {
				t.Fatal("expected an error")
			}
			if strings.Contains(err.Error(), "PRIVATE KEY") {
				t.Errorf("error repeats key material: %v", err)
			}
		})
	}
}

// TestClientOptionsKeepsConnectionStringTLS checks that setting certificate no
// longer discards the client certificate given by tlsCertificateKeyFile.
func TestClientOptionsKeepsConnectionStringTLS(t *testing.T) {
	caPEM, _ := testPEMPair(t, "ca")
	certPEM, keyPEM := testPEMPair(t, "client")
	file := filepath.Join(t.TempDir(), "client.pem")
	if err := os.WriteFile(file, []byte(certPEM+keyPEM), 0o600); err != nil {
		t.Fatal(err)
	}

	c := &ClientConfig{ConnectionString: "mongodb://h:27017/?tls=true&tlsCertificateKeyFile=" + file, Certificate: caPEM}
	opts, err := c.clientOptions()
	if err != nil {
		t.Fatalf("clientOptions: %v", err)
	}
	if opts.TLSConfig == nil || len(opts.TLSConfig.Certificates) != 1 {
		t.Fatalf("client certificate from tlsCertificateKeyFile was dropped: %+v", opts.TLSConfig)
	}
	if opts.TLSConfig.RootCAs == nil {
		t.Error("certificate was not applied")
	}
}

func TestClientOptionsAppNameAndServerAPI(t *testing.T) {
	c := &ClientConfig{Host: "h", Port: "27017", AppName: "terraform", ServerAPIVersion: "1"}
	opts, err := c.clientOptions()
	if err != nil {
		t.Fatalf("clientOptions: %v", err)
	}
	if opts.AppName == nil || *opts.AppName != "terraform" {
		t.Errorf("app name not set: %v", opts.AppName)
	}
	if opts.ServerAPIOptions == nil || opts.ServerAPIOptions.ServerAPIVersion != "1" {
		t.Errorf("server API not set: %+v", opts.ServerAPIOptions)
	}
	if opts.ServerAPIOptions != nil && opts.ServerAPIOptions.Strict != nil && *opts.ServerAPIOptions.Strict {
		t.Error("server API must not be strict")
	}

	plain, err := (&ClientConfig{Host: "h", Port: "27017"}).clientOptions()
	if err != nil {
		t.Fatal(err)
	}
	if plain.AppName != nil || plain.ServerAPIOptions != nil || plain.TLSConfig != nil {
		t.Errorf("defaults changed: app=%v api=%v tls=%v", plain.AppName, plain.ServerAPIOptions, plain.TLSConfig)
	}
}
