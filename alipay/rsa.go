// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipay

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/zhenmakes/paykoi"
)

func keyBytes(s string) []byte {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "-----BEGIN ") {
		block, rest := pem.Decode([]byte(s))
		if block == nil || len(rest) != 0 || len(block.Headers) != 0 {
			return nil
		}
		return block.Bytes
	}
	der, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil
	}
	return der
}

func parsePrivateKey(s string) *rsa.PrivateKey {
	der := keyBytes(s)
	if key, err := x509.ParsePKCS1PrivateKey(der); err == nil {
		return key
	}
	key, _ := x509.ParsePKCS8PrivateKey(der)
	priv, _ := key.(*rsa.PrivateKey)
	return priv
}

func parsePublicKey(s string) *rsa.PublicKey {
	der := keyBytes(s)
	if key, err := x509.ParsePKCS1PublicKey(der); err == nil {
		return key
	}
	key, _ := x509.ParsePKIXPublicKey(der)
	pub, _ := key.(*rsa.PublicKey)
	return pub
}

// Alipay signs sorted, unescaped, nonempty fields. sign_type participates in
// outgoing API signatures only. Incoming forms must already be decoded once.
func canonical(form url.Values, notification bool) []byte {
	keys := make([]string, 0, len(form))
	for name := range form {
		if name != "sign" && !(notification && name == "sign_type") && form.Get(name) != "" {
			keys = append(keys, name)
		}
	}
	sort.Strings(keys)
	for i, key := range keys {
		keys[i] = key + "=" + form.Get(key)
	}
	return []byte(strings.Join(keys, "&"))
}

func (c *Client) sign(data []byte) (string, error) {
	digest := sha256.Sum256(data)
	sig, err := rsa.SignPKCS1v15(rand.Reader, c.privateKey, crypto.SHA256, digest[:])
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(sig), nil
}

func (c *Client) verify(data []byte, signature, sn string) error {
	sig, err := base64.StdEncoding.DecodeString(signature)
	if err != nil {
		return paykoi.ErrInvalidSignature
	}
	digest := sha256.Sum256(data)
	verifyKey := func(key *rsa.PublicKey) bool {
		return rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], sig) == nil
	}
	if c.certs == nil {
		if verifyKey(c.publicKey) {
			return nil
		}
		return paykoi.ErrInvalidSignature
	}
	// Some notifications and V3 responses omit the serial. Only try the
	// locally pinned keys. A supplied serial always selects exactly one key.
	trusted := c.certs.current.Load().alipay
	now := time.Now()
	if sn != "" {
		if cert, ok := trusted[sn]; ok && cert.validAt(now) && verifyKey(cert.key) {
			return nil
		}
		return paykoi.ErrInvalidSignature
	}
	for _, cert := range trusted {
		if cert.validAt(now) && verifyKey(cert.key) {
			return nil
		}
	}
	return paykoi.ErrInvalidSignature
}
