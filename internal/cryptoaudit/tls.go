package cryptoaudit

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"

	"k8s.io/client-go/rest"
)

// TLSObservation is what one TLS handshake revealed. It never carries key material.
type TLSObservation struct {
	Endpoint    string
	Version     uint16
	KeyExchange tls.CurveID
	Leaf        CertInfo
	// Verified is true when the chain verified against this machine's roots (probe only).
	Verified bool
	// VerifyError is a short reason when verification failed (probe only).
	VerifyError string
	// NoModernTLS is true when the server refused TLS 1.2 and 1.3 outright (probe only).
	NoModernTLS bool
}

// CertInfo summarizes a certificate's public key and validity window.
type CertInfo struct {
	Subject   string
	KeyAlgo   string // RSA | ECDSA | Ed25519 | ML-DSA | unknown
	KeyBits   int    // RSA modulus or ECDSA curve size; 0 when not applicable
	NotBefore time.Time
	NotAfter  time.Time
}

// Label is a short human form such as "ECDSA P-256" or "RSA-2048".
func (c CertInfo) Label() string {
	switch {
	case c.KeyAlgo == "RSA" && c.KeyBits > 0:
		return fmt.Sprintf("RSA-%d", c.KeyBits)
	case c.KeyAlgo == "ECDSA" && c.KeyBits > 0:
		return fmt.Sprintf("ECDSA P-%d", c.KeyBits)
	case c.KeyAlgo != "":
		return c.KeyAlgo
	default:
		return "unknown"
	}
}

// hybridPQ reports whether a negotiated key exchange is a hybrid post-quantum KEM.
func hybridPQ(id tls.CurveID) bool {
	switch id {
	case tls.X25519MLKEM768, tls.SecP256r1MLKEM768, tls.SecP384r1MLKEM1024:
		return true
	default:
		return false
	}
}

// describeCert extracts public-key facts from a parsed certificate.
func describeCert(cert *x509.Certificate) CertInfo {
	info := CertInfo{
		Subject:   cert.Subject.CommonName,
		NotBefore: cert.NotBefore,
		NotAfter:  cert.NotAfter,
		KeyAlgo:   "unknown",
	}
	if info.Subject == "" && len(cert.DNSNames) > 0 {
		info.Subject = cert.DNSNames[0]
	}
	switch pub := cert.PublicKey.(type) {
	case *rsa.PublicKey:
		info.KeyAlgo = "RSA"
		info.KeyBits = pub.N.BitLen()
	case *ecdsa.PublicKey:
		info.KeyAlgo = "ECDSA"
		if pub.Curve != nil {
			info.KeyBits = pub.Curve.Params().BitSize
		}
	case ed25519.PublicKey:
		info.KeyAlgo = "Ed25519"
	default:
		if strings.Contains(strings.ToUpper(cert.PublicKeyAlgorithm.String()), "ML-DSA") {
			info.KeyAlgo = "ML-DSA"
		}
	}
	return info
}

// parseFirstCert decodes the first CERTIFICATE block of a PEM bundle.
// Only public certificate data is parsed; private keys are never read.
func parseFirstCert(pemData []byte) (*x509.Certificate, error) {
	rest := pemData
	for len(rest) > 0 {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		return x509.ParseCertificate(block.Bytes)
	}
	return nil, fmt.Errorf("no CERTIFICATE block found")
}

// ProbeAPIServer performs one TLS handshake against the API server in cfg.
// It sends no HTTP request and changes nothing on the cluster.
func ProbeAPIServer(ctx context.Context, cfg *rest.Config, timeout time.Duration) (TLSObservation, error) {
	if cfg == nil {
		return TLSObservation{}, fmt.Errorf("rest config required")
	}
	u, err := url.Parse(cfg.Host)
	if err != nil || u.Host == "" {
		// rest.Config.Host may be a bare host:port.
		u, err = url.Parse("https://" + strings.TrimPrefix(cfg.Host, "//"))
		if err != nil || u.Host == "" {
			return TLSObservation{}, fmt.Errorf("parse API server host %q", cfg.Host)
		}
	}
	if u.Scheme == "http" {
		return TLSObservation{}, fmt.Errorf("API server host %q is not https", cfg.Host)
	}
	addr := u.Host
	if u.Port() == "" {
		addr = net.JoinHostPort(u.Hostname(), "443")
	}

	tlsCfg, err := rest.TLSConfigFor(cfg)
	if err != nil {
		return TLSObservation{}, fmt.Errorf("tls config: %w", err)
	}
	if tlsCfg == nil {
		tlsCfg = &tls.Config{}
	}
	if tlsCfg.ServerName == "" {
		tlsCfg.ServerName = u.Hostname()
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	d := &tls.Dialer{NetDialer: &net.Dialer{Timeout: timeout}, Config: tlsCfg}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return TLSObservation{}, fmt.Errorf("tls handshake with %s: %w", addr, err)
	}
	defer conn.Close()

	tc, ok := conn.(*tls.Conn)
	if !ok {
		return TLSObservation{}, fmt.Errorf("unexpected connection type %T", conn)
	}
	st := tc.ConnectionState()
	obs := TLSObservation{Endpoint: addr, Version: st.Version, KeyExchange: st.CurveID}
	if len(st.PeerCertificates) > 0 {
		obs.Leaf = describeCert(st.PeerCertificates[0])
	}
	return obs, nil
}

// clientCertFromConfig returns the kubeconfig client certificate, if the context uses one.
func clientCertFromConfig(cfg *rest.Config) (*x509.Certificate, error) {
	if cfg == nil {
		return nil, nil
	}
	data := cfg.CertData
	if len(data) == 0 && cfg.CertFile != "" {
		b, err := readFile(cfg.CertFile)
		if err != nil {
			return nil, fmt.Errorf("read client cert: %w", err)
		}
		data = b
	}
	if len(data) == 0 {
		return nil, nil
	}
	return parseFirstCert(data)
}

func tlsVersionName(v uint16) string {
	if v == 0 {
		return "unknown"
	}
	return tls.VersionName(v)
}
