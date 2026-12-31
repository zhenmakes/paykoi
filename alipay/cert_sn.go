// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipay

import (
	"crypto/md5"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/zhenmakes/paykoi"
)

// MD5 is required by Alipay for this protocol identifier only. It does
// not authenticate a certificate, a signature or a chain of trust.
func certificateSN(cert *x509.Certificate) string {
	if cert == nil || cert.SerialNumber == nil {
		return ""
	}
	raw := cert.RawIssuer
	if len(raw) == 0 {
		var err error
		raw, err = asn1.Marshal(cert.Issuer.ToRDNSequence())
		if err != nil {
			return ""
		}
	}
	// pkix.Name.String regroups attributes and can change their order.
	// Match X500Principal.getName() by reversing the original RDNs only.
	var rdns []issuerRDNSET
	if rest, err := asn1.Unmarshal(raw, &rdns); err != nil || len(rest) != 0 {
		return ""
	}
	var text strings.Builder
	for i := len(rdns) - 1; i >= 0; i-- {
		if i != len(rdns)-1 {
			text.WriteByte(',')
		}
		for j, attr := range rdns[i] {
			if j > 0 {
				text.WriteByte('+')
			}
			writeIssuerAttribute(&text, attr.Type.String(), attr.Value)
		}
	}
	text.WriteString(cert.SerialNumber.String())
	// In FIPS-only mode Write returns an error and Sum would panic.
	h := md5.New()
	if _, err := h.Write([]byte(text.String())); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

// The SET suffix preserves each ASN.1 group and its encoded attribute order.
type issuerRDNSET []struct {
	Type  asn1.ObjectIdentifier
	Value asn1.RawValue
}

var issuerKeywords = map[string]string{
	"2.5.4.3": "CN", "2.5.4.6": "C", "2.5.4.7": "L", "2.5.4.8": "ST",
	"2.5.4.9": "STREET", "2.5.4.10": "O", "2.5.4.11": "OU",
	"0.9.2342.19200300.100.1.1": "UID", "0.9.2342.19200300.100.1.25": "DC",
}

func writeIssuerAttribute(out *strings.Builder, oid string, v asn1.RawValue) {
	name, known := issuerKeywords[oid]
	if !known {
		name = oid
	}
	out.WriteString(name)
	out.WriteByte('=')
	value, ok := issuerText(v)
	if !known || !ok {
		out.WriteByte('#')
		out.WriteString(hex.EncodeToString(v.FullBytes))
		return
	}
	// Java escapes all leading/trailing spaces and CRs, plus '=' and '#'
	// even in the middle of a value.
	first := len(value) - len(strings.TrimLeft(value, " \r"))
	end := len(strings.TrimRight(value, " \r"))
	for i, r := range value {
		if r == 0 {
			out.WriteString("\\00")
			continue
		}
		if i < first || i >= end || strings.ContainsRune(",=+<>#;\"\\", r) {
			out.WriteByte('\\')
		}
		out.WriteRune(r)
	}
}

func issuerText(v asn1.RawValue) (string, bool) {
	if v.Class != asn1.ClassUniversal || v.IsCompound {
		return "", false
	}
	switch v.Tag {
	case asn1.TagUTF8String:
		return string(v.Bytes), true
	case asn1.TagPrintableString, asn1.TagIA5String, asn1.TagT61String, asn1.TagGeneralString:
		var latin strings.Builder
		for _, b := range v.Bytes {
			latin.WriteRune(rune(b))
		}
		return latin.String(), true
	case asn1.TagBMPString:
		var text string
		_, err := asn1.Unmarshal(v.FullBytes, &text)
		return text, err == nil
	}
	return "", false
}

// rootCertificateSN follows the Java SDK's signature OID filter. Preserve
// bundle order, including repeated roots. The public key type is irrelevant.
func rootCertificateSN(certs []*x509.Certificate) (string, error) {
	var sns []string
	for _, cert := range certs {
		if cert == nil || !rsaCertificateSignature(cert) {
			continue
		}
		sn := certificateSN(cert)
		if sn == "" {
			return "", fmt.Errorf("%w: invalid Alipay root certificate", paykoi.ErrInvalidRequest)
		}
		sns = append(sns, sn)
	}
	if len(sns) == 0 {
		return "", fmt.Errorf("%w: no RSA-signed Alipay roots", paykoi.ErrInvalidRequest)
	}
	return strings.Join(sns, "_"), nil
}

func rsaCertificateSignature(cert *x509.Certificate) bool {
	if len(cert.Raw) != 0 {
		// Different OIDs can map to the same Go SignatureAlgorithm.
		var outer struct {
			TBS       asn1.RawValue
			Signature pkix.AlgorithmIdentifier
		}
		rest, err := asn1.Unmarshal(cert.Raw, &outer)
		return err == nil && len(rest) == 0 && strings.HasPrefix(outer.Signature.Algorithm.String(), "1.2.840.113549.1.1.")
	}
	switch cert.SignatureAlgorithm {
	case x509.MD2WithRSA, x509.MD5WithRSA, x509.SHA1WithRSA, x509.SHA256WithRSA, x509.SHA384WithRSA, x509.SHA512WithRSA,
		x509.SHA256WithRSAPSS, x509.SHA384WithRSAPSS, x509.SHA512WithRSAPSS:
		return true
	}
	return false
}
