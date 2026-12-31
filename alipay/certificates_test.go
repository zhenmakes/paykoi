// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipay

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhenmakes/paykoi"
)

type testCA struct {
	key  *rsa.PrivateKey
	cert *x509.Certificate
	pem  []byte
}

func makeTestCA(t *testing.T, parent *testCA, serial int64) *testCA {
	t.Helper()
	key := newKey(t)
	template := testCertTemplate(serial)
	template.IsCA = true
	template.KeyUsage = x509.KeyUsageCertSign
	cert, data := issueTestCertificate(t, parent, key, template)
	return &testCA{key, cert, data}
}

func testCertTemplate(serial int64) *x509.Certificate {
	return &x509.Certificate{
		SerialNumber: big.NewInt(serial),
		Subject:      pkix.Name{Country: []string{"CN"}, Organization: []string{"PayKoi tests"}, CommonName: "Test " + big.NewInt(serial).String()},
		NotBefore:    time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature,
	}
}

func issueTestCertificate(t *testing.T, ca *testCA, key *rsa.PrivateKey, template *x509.Certificate) (*x509.Certificate, []byte) {
	t.Helper()
	if ca == nil {
		ca = &testCA{key: key, cert: template}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func testCertificates(t *testing.T) (Config, Certificates, *rsa.PrivateKey, *rsa.PrivateKey) {
	t.Helper()
	app, provider := newKey(t), newKey(t)
	root := makeTestCA(t, nil, 1)
	cfg := testConfig(app, provider)
	cfg.AlipayPublicKey = ""
	_, a := issueTestCertificate(t, root, app, testCertTemplate(2))
	_, p := issueTestCertificate(t, root, provider, testCertTemplate(3))
	return cfg, Certificates{App: a, Alipay: p, Root: root.pem}, app, provider
}

func TestCertificateConfiguration(t *testing.T) {
	cfg, certs, app, provider := testCertificates(t)
	other := makeTestCA(t, nil, 100)
	common := testConfig(app, provider)
	if strings.Contains(fmt.Sprintf("%+v %#v", common, common), common.PrivateKey) {
		t.Fatal("config formatting exposed the private key")
	}
	if _, err := NewWithOptions(common, Options{Certificates: &certs}); !errors.Is(err, paykoi.ErrInvalidRequest) {
		t.Fatal("mixed credentials accepted")
	}
	direct, err := New(common)
	if err != nil || !errors.Is(direct.ReloadCertificates(certs), paykoi.ErrUnsupported) {
		t.Fatal("cannot switch modes by rotating certificates")
	}
	joined := func(a, b []byte) []byte { return bytes.Join([][]byte{a, b}, nil) }
	for name, change := range map[string]func(*Certificates){
		"missing app":       func(c *Certificates) { c.App = nil },
		"missing Alipay":    func(c *Certificates) { c.Alipay = nil },
		"missing root":      func(c *Certificates) { c.Root = nil },
		"wrong root":        func(c *Certificates) { c.Root = other.pem },
		"leaf as root":      func(c *Certificates) { c.Root = c.App },
		"CA as signing key": func(c *Certificates) { c.Alipay = c.Root },
		"wrong app key":     func(c *Certificates) { c.App = c.Alipay },
		"same key":          func(c *Certificates) { c.Alipay = c.App },
		"ambiguous app":     func(c *Certificates) { c.App = joined(c.App, c.Alipay) },
		"duplicate serial":  func(c *Certificates) { c.Alipay = joined(c.Alipay, c.Alipay) },
		"invalid DER":       func(c *Certificates) { c.Root = []byte{0x30, 0x04} },
		"broken block":      func(c *Certificates) { c.Root = joined([]byte("-----BEGIN CERTIFICATE-----\n!\n"), c.Root) },
		"invalid PEM":       func(c *Certificates) { c.App = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte{1}}) },
		"trailing data":     func(c *Certificates) { c.Root = joined(c.Root, []byte("garbage")) },
		"untrusted Alipay":  func(c *Certificates) { _, c.Alipay = issueTestCertificate(t, other, provider, testCertTemplate(43)) },
	} {
		t.Run(name, func(t *testing.T) {
			bad := certs
			change(&bad)
			if c, err := NewWithOptions(cfg, Options{Certificates: &bad}); c != nil || !errors.Is(err, paykoi.ErrInvalidRequest) {
				t.Fatalf("invalid configuration returned client=%v, error=%v", c, err)
			}
		})
	}
}

func TestCertificateLocalCheckout(t *testing.T) {
	cfg, certs, app, _ := testCertificates(t)
	c, err := NewWithOptions(cfg, Options{Environment: Production, Protocol: V3, Certificates: &certs})
	if err != nil {
		t.Fatal(err)
	}
	req := paykoi.StartRequest{Order: paykoi.CreateRequest{OrderID: "Q001", Subject: "Tea", Amount: paykoi.Amount{Minor: 100, Currency: paykoi.CNY}}}
	for _, start := range []func(context.Context, paykoi.StartRequest) (paykoi.CheckoutSession, error){c.Start, c.StartWAP, c.StartApp} {
		checkout, err := start(t.Context(), req)
		if err != nil || checkout.Account.Environment != "production" {
			t.Fatalf("local checkout: %v", err)
		}
		var raw string
		switch action := checkout.Next.(type) {
		case paykoi.Redirect:
			var found bool
			raw, found = strings.CutPrefix(action.URL, "https://openapi.alipay.com/gateway.do?")
			if !found {
				t.Fatal("unexpected checkout URL")
			}
		case AppOrder:
			raw = action.OrderString
		default:
			t.Fatal("missing checkout action")
		}
		fields, err := url.ParseQuery(raw)
		set := c.certs.current.Load()
		if err != nil || fields.Get("app_cert_sn") != set.appSN || fields.Get("alipay_root_cert_sn") != set.rootSN ||
			fields.Get("sign") != signText(t, app, string(canonical(fields, false))) {
			t.Fatal("certificate identifiers missing or unsigned in checkout")
		}
	}
}

func TestCertificateFilesAndChains(t *testing.T) {
	root := makeTestCA(t, nil, 1)
	intermediate := makeTestCA(t, root, 2)
	app, provider := newKey(t), newKey(t)
	cfg := testConfig(app, provider)
	cfg.AlipayPublicKey = ""
	appCert, _ := issueTestCertificate(t, root, app, testCertTemplate(3))
	providerCert, p := issueTestCertificate(t, intermediate, provider, testCertTemplate(4))
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		t.Helper()
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, data, 0600); err != nil {
			t.Fatal(err)
		}
		return file
	}
	// A non-RSA root that crypto/x509 cannot decode is not a trust anchor.
	sm, err := asn1.Marshal(struct {
		TBS       asn1.RawValue
		Algorithm pkix.AlgorithmIdentifier
		Signature asn1.BitString
	}{asn1.RawValue{Tag: 16, IsCompound: true}, pkix.AlgorithmIdentifier{Algorithm: asn1.ObjectIdentifier{1, 2, 156, 10197, 1, 501}}, asn1.BitString{}})
	if err != nil {
		t.Fatal(err)
	}
	ignored := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: sm})
	input, err := LoadCertificates(write("app.der", appCert.Raw), write("provider.crt", append(p, intermediate.pem...)), write("root.crt", append(ignored, root.pem...)))
	if err != nil {
		t.Fatal(err)
	}
	c, err := NewWithOptions(cfg, Options{Certificates: input, Protocol: V3})
	if err != nil {
		t.Fatal(err)
	}
	clear(input.App)
	clear(input.Root)
	clear(input.Alipay)
	snapshot := c.certs.current.Load()
	if snapshot.appSN != certificateSN(appCert) || snapshot.rootSN != certificateSN(root.cert) || len(snapshot.alipay) != 1 {
		t.Fatal("unexpected active certificates")
	}
	verifyOne(t, c, signedNotice(t, provider, map[string]string{"alipay_cert_sn": certificateSN(providerCert)}))
	if _, err := LoadCertificates(filepath.Join(dir, "missing"), "", ""); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("expected missing file error")
	}
}

func TestCertificateLifetime(t *testing.T) {
	root := makeTestCA(t, nil, 1)
	app, provider := newKey(t), newKey(t)
	cfg := testConfig(app, provider)
	cfg.AlipayPublicKey = ""
	now := time.Now()
	_, a := issueTestCertificate(t, root, app, testCertTemplate(2))
	template := testCertTemplate(3)
	template.NotAfter = now.Add(time.Hour)
	_, p := issueTestCertificate(t, root, provider, template)
	certs := Certificates{App: a, Alipay: p, Root: root.pem}
	c, err := NewWithOptions(cfg, Options{Certificates: &certs})
	if err != nil {
		t.Fatal(err)
	}
	for _, at := range []time.Time{now.Add(-2 * time.Hour), now.Add(2 * time.Hour), now.Add(25 * time.Hour)} {
		if _, err := c.signedForm("alipay.trade.query", at, nil, "", ""); !errors.Is(err, paykoi.ErrInvalidRequest) {
			t.Fatal("signed with an expired or future certificate")
		}
	}
	for _, change := range []func(*x509.Certificate){
		func(p *x509.Certificate) { p.NotAfter = now.Add(-time.Minute) },
		func(p *x509.Certificate) { p.NotBefore = now.Add(time.Hour) },
		func(p *x509.Certificate) { p.KeyUsage = x509.KeyUsageKeyEncipherment },
	} {
		bad := testCertTemplate(4)
		change(bad)
		_, certs.Alipay = issueTestCertificate(t, root, provider, bad)
		if err := c.ReloadCertificates(certs); !errors.Is(err, paykoi.ErrInvalidRequest) {
			t.Fatal("invalid certificate installed")
		}
	}
	// Failed reloads preserve the original snapshot.
	verifyOne(t, c, signedNotice(t, provider, nil))
	// Advance the verification window without sleeping or changing the clock.
	old := c.certs.current.Load()
	expired := *old
	expired.alipay = map[string]verifiedCertificate{}
	for sn, cert := range old.alipay {
		cert.until = now.Add(-time.Second)
		expired.alipay[sn] = cert
	}
	c.certs.current.Store(&expired)
	if _, err := c.VerifyNotify(signedNotice(t, provider, nil)); !errors.Is(err, paykoi.ErrInvalidSignature) {
		t.Fatal("expired signing certificate accepted")
	}
	if _, err := c.v3Request(t.Context(), "alipay.trade.query", nil, ""); !errors.Is(err, paykoi.ErrInvalidRequest) {
		t.Fatal("V3 request created without a valid verification certificate")
	}
}

func TestCertificateRollover(t *testing.T) {
	root := makeTestCA(t, nil, 1)
	app, first, second := newKey(t), newKey(t), newKey(t)
	_, a := issueTestCertificate(t, root, app, testCertTemplate(2))
	old, p := issueTestCertificate(t, root, first, testCertTemplate(3))
	next, q := issueTestCertificate(t, root, second, testCertTemplate(4))
	original := Certificates{App: a, Alipay: p, Root: root.pem}
	overlap := Certificates{App: a, Alipay: bytes.Join([][]byte{p, q}, nil), Root: root.pem}
	updated := Certificates{App: a, Alipay: q, Root: root.pem}
	cfg := testConfig(app, first)
	s, err := NewISV(ISVConfig{AppID: cfg.AppID, PrivateKey: cfg.PrivateKey, Certificates: &original})
	if err != nil {
		t.Fatal(err)
	}
	// Bind a merchant through a real signed exchange. Each request is
	// intercepted locally, including the lookup made after rotation.
	signingKey, signingSN := first, certificateSN(old)
	var requests int
	s.client.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		if r.ParseForm() != nil || r.PostForm.Get("app_cert_sn") == "" || r.PostForm.Get("alipay_root_cert_sn") != certificateSN(root.cert) ||
			r.PostForm.Get("sign") != signText(t, app, string(canonical(r.PostForm, false))) {
			t.Fatal("invalid ISV certificate signature")
		}
		method := r.PostForm.Get("method")
		var fields string
		requests++
		switch method {
		case tokenMethod:
			fields = grantResponse
		case grantQueryMethod:
			fields = grantStatus
		case "alipay.trade.query":
			if r.PostForm.Get("app_auth_token") != "auth+A/1=" {
				t.Fatal("lost merchant binding after rotation")
			}
			fields = environmentTrade + `,"auth_app_id":"23456","seller_id":"67890"`
		default:
			t.Fatal("unexpected outbound operation")
		}
		raw := `{"code":"10000",` + fields + `}`
		key := strings.ReplaceAll(method, ".", "_") + "_response"
		body := `{"` + key + `":` + raw + `,"sign":"` + signText(t, signingKey, raw) + `","alipay_cert_sn":"` + signingSN + `"}`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	grant, err := s.Exchange(t.Context(), "one-time")
	if err != nil {
		t.Fatal(err)
	}
	merchant, err := s.Merchant(t.Context(), grant)
	if err != nil {
		t.Fatal(err)
	}
	if err := merchant.ReloadCertificates(updated); !errors.Is(err, paykoi.ErrUnsupported) {
		t.Fatal("merchant changed shared ISV certificates")
	}
	verifier, err := s.Notifications(merchant.account())
	if err != nil {
		t.Fatal(err)
	}
	notice := func(key *rsa.PrivateKey, sn string) url.Values {
		return signedNotice(t, key, map[string]string{"auth_app_id": "23456", "alipay_cert_sn": sn})
	}
	f1, f2 := notice(first, certificateSN(old)), notice(second, certificateSN(next))
	checkRejectedISVEvent(t, verifier, f2, paykoi.ErrInvalidSignature)
	if err := s.ReloadCertificates(overlap); err != nil {
		t.Fatal(err)
	}
	for _, f := range []url.Values{f1, f2, notice(first, ""), notice(second, "")} {
		verifyOne(t, merchant, f)
		if _, err := verifier.VerifyEvents(t.Context(), tradeInput(f)); err != nil {
			t.Fatal(err)
		}
	}
	checkRejectedISVEvent(t, verifier, notice(first, certificateSN(next)), paykoi.ErrInvalidSignature)
	msg := messageForm(t, second, `{"change_type":"active","subscription":{"subscription_id":"S1"}}`, map[string]string{
		"auth_app_id": "23456", "seller_id": "67890", "alipay_cert_sn": certificateSN(next),
	})
	if _, err := verifier.Messages().VerifyEvents(t.Context(), tradeInput(msg)); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		for range 10 {
			for _, certs := range []Certificates{updated, overlap} {
				if err := s.ReloadCertificates(certs); err != nil {
					t.Error(err)
					return
				}
			}
		}
	})
	for range 3 {
		wg.Go(func() {
			for range 20 {
				if _, err := merchant.VerifyNotify(f2); err != nil {
					t.Error(err)
					return
				}
				if _, err := verifier.VerifyEvents(t.Context(), tradeInput(f2)); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Wait()
	if err := s.ReloadCertificates(updated); err != nil {
		t.Fatal(err)
	}
	checkRejectedISVEvent(t, verifier, f1, paykoi.ErrInvalidSignature)
	verifyOne(t, merchant, f2)
	signingKey, signingSN = second, certificateSN(next)
	got, err := merchant.Lookup(t.Context(), paykoi.PaymentRef{OrderID: "A_123"})
	if err != nil || got.Account != merchant.account() || got.State != paykoi.PaymentPaid || requests != 3 {
		t.Fatalf("lookup with rotated certificate: %v, requests %d", err, requests)
	}
}
