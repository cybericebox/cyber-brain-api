package client

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"time"
)

// Credentials are what a client authenticates with. The key never leaves the client; store it as a secret. CAPEM is one
// or several certificates.
type Credentials struct {
	CertificatePEM, KeyPEM, CAPEM []byte
}

// NewKey makes an ECDSA P-256 key, PKCS #8 in PEM.
func NewKey() ([]byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

// CSR is a certificate request for the key. The server names the tenant, so the subject is a placeholder.
func CSR(keyPEM []byte) ([]byte, error) {
	block, _ := pem.Decode(keyPEM)
	if block == nil {
		return nil, errors.New("client: the key is not PEM")
	}
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("client: the key: %w", err)
	}
	signer, ok := key.(crypto.Signer)
	if !ok {
		return nil, errors.New("client: the key cannot sign")
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: "client"}}, signer)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}), nil
}

// Leaf is the client certificate of the credentials, parsed: its CommonName is the tenant.
func (c Credentials) Leaf() (*x509.Certificate, error) {
	pair, err := tls.X509KeyPair(c.CertificatePEM, c.KeyPEM)
	if err != nil {
		return nil, fmt.Errorf("client: certificate and key: %w", err)
	}
	return x509.ParseCertificate(pair.Certificate[0])
}

// RenewDue says two thirds of the certificate's lifetime have passed.
func (c Credentials) RenewDue(now time.Time) (bool, error) {
	leaf, err := c.Leaf()
	if err != nil {
		return false, err
	}
	return !now.Before(leaf.NotBefore.Add(leaf.NotAfter.Sub(leaf.NotBefore) * 2 / 3)), nil
}

// verify checks that the certificate belongs to the key and that the CA can be read. The CA verifies the servers; who
// signed the client certificate is the server's business.
func (c Credentials) verify() error {
	if _, err := c.Leaf(); err != nil {
		return err
	}
	_, err := pool(c.CAPEM)
	return err
}

func pool(caPEM []byte) (*x509.CertPool, error) {
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(caPEM) {
		return nil, errors.New("client: the CA holds no certificate")
	}
	return roots, nil
}

func (c Credentials) tlsConfig() (*tls.Config, error) {
	pair, err := tls.X509KeyPair(c.CertificatePEM, c.KeyPEM)
	if err != nil {
		return nil, fmt.Errorf("client: certificate and key: %w", err)
	}
	roots, err := pool(c.CAPEM)
	if err != nil {
		return nil, err
	}
	return &tls.Config{Certificates: []tls.Certificate{pair}, RootCAs: roots, MinVersion: tls.VersionTLS13}, nil
}
