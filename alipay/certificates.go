// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipay

import (
	"bytes"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/pem"
	"fmt"
	"os"
	"sync/atomic"
	"time"

	"github.com/zhenmakes/paykoi"
)

// Certificates contains one application certificate, the pinned Alipay
// signing certificates and the Alipay root bundle. Each accepts a single
// DER certificate or PEM blocks. Include intermediates with their leaves.
type Certificates struct {
	App, Alipay, Root []byte
}

// LoadCertificates reads local files in application, Alipay, root order.
// Clients validate the contents before installing them.
func LoadCertificates(appPath, alipayPath, rootPath string) (*Certificates, error) {
	c := &Certificates{}
	for _, f := range []struct {
		path, name string
		dst        *[]byte
	}{
		{appPath, "application", &c.App},
		{alipayPath, "Alipay", &c.Alipay},
		{rootPath, "root", &c.Root},
	} {
		data, err := os.ReadFile(f.path)
		if err != nil {
			return nil, fmt.Errorf("alipay: read %s certificate: %w", f.name, err)
		}
		*f.dst = data
	}
	return c, nil
}

// One immutable snapshot is shared by the ISV, bound merchants and local
// notification verifiers. No private keys are held by this store.
type certificateStore struct {
	current atomic.Pointer[certificateSet]
}

type certificateSet struct {
	appSN, rootSN string
	app           verifiedCertificate
	alipay        map[string]verifiedCertificate
}

// Include the validity window of the full verified path, even when the
// signing certificate expires later than its issuer.
type verifiedCertificate struct {
	key         *rsa.PublicKey
	from, until time.Time
}

func (v verifiedCertificate) validAt(at time.Time) bool {
	return !at.Before(v.from) && !at.After(v.until)
}

func (s *certificateStore) forSigning(now time.Time) (*certificateSet, error) {
	set := s.current.Load()
	if !set.app.validAt(now) {
		return nil, fmt.Errorf("%w: application certificate outside its validity period", paykoi.ErrInvalidRequest)
	}
	for _, cert := range set.alipay {
		if cert.validAt(now) {
			return set, nil
		}
	}
	return nil, fmt.Errorf("%w: no current Alipay certificate", paykoi.ErrInvalidRequest)
}

// ReloadCertificates atomically replaces the entire trusted set. Include
// both old and new Alipay certificates during rollover. Changing the app
// private key requires a new client. An error leaves the previous set intact.
func (c *Client) ReloadCertificates(input Certificates) error {
	if c.certs == nil || c.authAppID != "" {
		return fmt.Errorf("%w: reload on the owning certificate client", paykoi.ErrUnsupported)
	}
	next, err := buildCertificates(input, &c.privateKey.PublicKey, time.Now())
	if err != nil {
		return err
	}
	c.certs.current.Store(next)
	return nil
}

// ReloadCertificates updates this ISV and its existing merchant clients and
// notification verifiers in one operation.
func (s *ISV) ReloadCertificates(input Certificates) error {
	return s.client.ReloadCertificates(input)
}

func buildCertificates(input Certificates, appKey *rsa.PublicKey, now time.Time) (*certificateSet, error) {
	roots, err := parseBundle(input.Root, "root", true)
	if err != nil {
		return nil, err
	}
	trusted := x509.NewCertPool()
	for _, cert := range roots {
		if !cert.IsCA {
			return nil, fmt.Errorf("%w: expected an Alipay CA certificate", paykoi.ErrInvalidRequest)
		}
		if rsaCertificateSignature(cert) {
			trusted.AddCert(cert)
		}
	}
	rootSN, err := rootCertificateSN(roots)
	if err != nil {
		return nil, err
	}
	apps, err := verifyBundle(input.App, "application", trusted, now)
	if err != nil {
		return nil, err
	}
	if len(apps) != 1 {
		return nil, fmt.Errorf("%w: expected one application certificate", paykoi.ErrInvalidRequest)
	}
	set := &certificateSet{rootSN: rootSN}
	for sn, cert := range apps {
		if !cert.key.Equal(appKey) {
			return nil, fmt.Errorf("%w: application certificate does not match private key", paykoi.ErrInvalidRequest)
		}
		set.appSN, set.app = sn, cert
	}
	set.alipay, err = verifyBundle(input.Alipay, "Alipay", trusted, now)
	if err != nil {
		return nil, err
	}
	for sn, cert := range set.alipay {
		if sn == set.appSN || cert.key.Equal(appKey) {
			return nil, fmt.Errorf("%w: expected a separate Alipay certificate", paykoi.ErrInvalidRequest)
		}
	}
	return set, nil
}

func verifyBundle(data []byte, role string, roots *x509.CertPool, now time.Time) (map[string]verifiedCertificate, error) {
	certs, err := parseBundle(data, role, false)
	if err != nil {
		return nil, err
	}
	intermediates := x509.NewCertPool()
	for _, cert := range certs {
		if cert.IsCA {
			intermediates.AddCert(cert)
		}
	}
	out := make(map[string]verifiedCertificate)
	for _, cert := range certs {
		if cert.IsCA {
			continue
		}
		key, ok := cert.PublicKey.(*rsa.PublicKey)
		if !ok || key.N.BitLen() < 2048 || (cert.KeyUsage != 0 && cert.KeyUsage&x509.KeyUsageDigitalSignature == 0) {
			return nil, fmt.Errorf("%w: expected a %s RSA signing certificate of at least 2048 bits", paykoi.ErrInvalidRequest, role)
		}
		sn := certificateSN(cert)
		if _, duplicate := out[sn]; sn == "" || duplicate {
			return nil, fmt.Errorf("%w: missing or duplicate %s certificate SN", paykoi.ErrInvalidRequest, role)
		}
		chains, err := cert.Verify(x509.VerifyOptions{
			Roots: roots, Intermediates: intermediates, CurrentTime: now,
			KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny},
		})
		if err != nil {
			return nil, fmt.Errorf("%w: %s certificate verification: %w", paykoi.ErrInvalidRequest, role, err)
		}
		v := verifiedCertificate{key: key, from: cert.NotBefore, until: cert.NotAfter}
		for _, issuer := range chains[0][1:] {
			if issuer.NotBefore.After(v.from) {
				v.from = issuer.NotBefore
			}
			if issuer.NotAfter.Before(v.until) {
				v.until = issuer.NotAfter
			}
		}
		out[sn] = v
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: missing %s signing certificate", paykoi.ErrInvalidRequest, role)
	}
	return out, nil
}

func parseBundle(data []byte, role string, root bool) ([]*x509.Certificate, error) {
	invalid := fmt.Errorf("%w: invalid %s certificate data", paykoi.ErrInvalidRequest, role)
	// ParseCertificate may retain slices of the input. Never retain a
	// reference to caller-owned buffers after returning.
	if len(data) == 0 {
		return nil, invalid
	}
	if data[0] == 0x30 {
		cert, err := x509.ParseCertificate(bytes.Clone(data))
		if err != nil {
			return nil, invalid
		}
		return []*x509.Certificate{cert}, nil
	}
	const begin = "-----BEGIN CERTIFICATE-----"
	var result []*x509.Certificate
	for rest := bytes.TrimSpace(data); len(rest) > 0; {
		if !bytes.HasPrefix(rest, []byte(begin)) {
			return nil, invalid
		}
		block, tail := pem.Decode(rest)
		// pem.Decode can silently skip a malformed block before a valid one.
		if block == nil || block.Type != "CERTIFICATE" || len(block.Headers) != 0 ||
			bytes.Count(rest[:len(rest)-len(tail)], []byte("-----BEGIN ")) != 1 {
			return nil, invalid
		}
		rest = bytes.TrimSpace(tail)
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			if root && sm2Root(block.Bytes) {
				continue
			}
			return nil, invalid
		}
		result = append(result, cert)
	}
	if len(result) == 0 {
		return nil, invalid
	}
	return result, nil
}

// Some root bundles also include SM2-with-SM3 certificates, which Go's
// x509 parser may reject. These are never trusted or advertised for RSA2.
func sm2Root(der []byte) bool {
	var outer struct {
		TBS       asn1.RawValue
		Algorithm pkix.AlgorithmIdentifier
		Signature asn1.BitString
	}
	rest, err := asn1.Unmarshal(der, &outer)
	return err == nil && len(rest) == 0 && outer.Algorithm.Algorithm.String() == "1.2.156.10197.1.501"
}
