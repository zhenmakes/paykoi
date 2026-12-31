// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipay

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"errors"
	"math/big"
	"testing"
	"time"

	"github.com/zhenmakes/paykoi"
)

// Golden vectors from JDK 21, using X500Principal(der).getName() followed by
// the decimal serial number, UTF-8 and the Alipay SDK's MD5 encoding.
func TestCertificateSNJava(t *testing.T) {
	for _, tc := range []struct {
		name, issuerDER, serial, want string
	}{
		{
			"separate OU groups, escaped punctuation and large serial",
			"307c310b300906035504061302434e3111300f060355040813085a68656a69616e67" +
				"3111300f0603550407130848616e677a686f753111300f060355040a13084d65726368616e74" +
				"310d300b060355040b13044e657874310e300c060355040b13054669727374" +
				"311530130603550403130c546573742c20526f6f742b41",
			"123456789012345678901234567890", "8b99d7c1141d9be9b8f1972839f5eace",
		},
		{
			"nonstandard RDN order, UTF-8, edge spaces, equals and hash",
			"3036310b300906035504061302434e3113301106035504030c0a2020e4b8ade696873b20" +
				"31123010060355040a0c09466f6f3d4261722332",
			"42", "9c55578a5ef534461fe378d863a42817",
		},
		{
			"multivalued RDN, UID, DC and unrecognized attribute",
			"3058310b300906035504061302434e310c300a06035504051303313233" +
				"31173015060a0992268993f22c64011916076578616d706c65" +
				"3122300e060355040313074578616d706c653010060a0992268993f22c64010113023233",
			"123", "93acada0707a19725607ec251b2e5c94",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			der, err := hex.DecodeString(tc.issuerDER)
			if err != nil {
				t.Fatal(err)
			}
			serial, ok := new(big.Int).SetString(tc.serial, 10)
			if !ok {
				t.Fatal("invalid serial fixture")
			}
			if got := certificateSN(&x509.Certificate{RawIssuer: der, SerialNumber: serial}); got != tc.want {
				t.Fatalf("got %s, want %s", got, tc.want)
			}
		})
	}
}

func TestRootCertificateSN(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	issuer := pkix.Name{
		CommonName: "Sandbox CA", Country: []string{"CN"},
		Organization: []string{"Example"}, OrganizationalUnit: []string{"Test"},
	}
	makeCert := func(serial int64, alg x509.SignatureAlgorithm) *x509.Certificate {
		t.Helper()
		tmpl := &x509.Certificate{
			SerialNumber: big.NewInt(serial), Subject: issuer, SignatureAlgorithm: alg,
			NotBefore: time.Unix(0, 0), NotAfter: time.Unix(2_000_000_000, 0),
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		cert, err := x509.ParseCertificate(der)
		if err != nil {
			t.Fatal(err)
		}
		return cert
	}
	first := makeCert(7, x509.SHA256WithRSA)
	second := makeCert(8, x509.SHA384WithRSA)
	pss := makeCert(9, x509.SHA512WithRSAPSS)
	legacy := &x509.Certificate{Issuer: issuer, SerialNumber: big.NewInt(10), SignatureAlgorithm: x509.SHA1WithRSA}
	other := &x509.Certificate{PublicKeyAlgorithm: x509.RSA, SignatureAlgorithm: x509.ECDSAWithSHA256}
	got, err := rootCertificateSN([]*x509.Certificate{second, other, first, pss, legacy, first})
	const want = "02256a8906c07bdaf11f3f7d90f32d56_e15c41372f8727692a816373cdaf0607_" +
		"5c2a1b38500eda8cec216ecad16d3b5d_92f3712abbfe5dfd81c0996e699ddc14_e15c41372f8727692a816373cdaf0607"
	if err != nil || got != want {
		t.Fatalf("got %q, %v; want %q", got, err, want)
	}
	for _, bundle := range [][]*x509.Certificate{nil, {other}, {nil}, {{SignatureAlgorithm: x509.SHA256WithRSA}}} {
		if got, err := rootCertificateSN(bundle); got != "" || !errors.Is(err, paykoi.ErrInvalidRequest) {
			t.Error("expected an invalid request for unusable roots")
		}
	}
}
