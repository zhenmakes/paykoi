// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipayisv

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"net/url"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zhenmakes/paykoi"
	"github.com/zhenmakes/paykoi/alipay"
)

func testFlow(t *testing.T) *Flow {
	t.Helper()
	key := func() *rsa.PrivateKey {
		k, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	isv, err := alipay.NewISV(alipay.ISVConfig{
		AppID:           "12345",
		PrivateKey:      base64.StdEncoding.EncodeToString(x509.MarshalPKCS1PrivateKey(key())),
		AlipayPublicKey: base64.StdEncoding.EncodeToString(x509.MarshalPKCS1PublicKey(&key().PublicKey)),
	})
	if err != nil {
		t.Fatal(err)
	}
	return New(isv, "https://merchant.example/callback")
}

func callback(t *testing.T, f *Flow, session string) string {
	t.Helper()
	link, err := f.Begin(session)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(link)
	if err != nil || u.Query().Get("state") == "" {
		t.Fatal("missing authorization state")
	}
	q := u.Query()
	return url.Values{
		"app_id": q["app_id"], "state": q["state"], "app_auth_code": {"example-code"},
	}.Encode()
}

func TestCompleteOnce(t *testing.T) {
	f := testFlow(t)
	if _, err := f.Begin(""); !errors.Is(err, paykoi.ErrInvalidRequest) {
		t.Fatal("accepted an empty session")
	}
	// A canceled context stops Exchange before it can make an HTTP request.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	first := callback(t, f, "a")
	second := callback(t, f, "b")
	for _, raw := range []string{second, first + "&state=duplicate", first + "&bad=%zz"} {
		if _, err := f.Complete(ctx, "a", raw); !errors.Is(err, paykoi.ErrInvalidResponse) {
			t.Error("accepted an invalid callback")
		}
	}
	results := make(chan error, 8)
	for range cap(results) {
		go func() {
			_, err := f.Complete(ctx, "a", first)
			results <- err
		}()
	}
	exchanges := 0
	for range cap(results) {
		err := <-results
		if errors.Is(err, context.Canceled) {
			exchanges++
		} else if !errors.Is(err, paykoi.ErrInvalidResponse) {
			t.Fatal("unexpected callback error")
		}
	}
	if exchanges != 1 {
		t.Fatalf("expected one exchange attempt, got %d", exchanges)
	}
	if _, err := f.Complete(ctx, "a", first); !errors.Is(err, paykoi.ErrInvalidResponse) {
		t.Error("failed exchange allowed a replay")
	}
	if _, err := f.Complete(ctx, "b", second); !errors.Is(err, context.Canceled) {
		t.Error("other session was disturbed")
	}
}

func TestReplacementAndExpiry(t *testing.T) {
	f := testFlow(t)
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		old := callback(t, f, "a")
		time.Sleep(time.Minute)
		fresh := callback(t, f, "a")
		if _, err := f.Complete(ctx, "a", old); !errors.Is(err, paykoi.ErrInvalidResponse) {
			t.Error("superseded link was accepted")
		}
		time.Sleep(lifetime - time.Minute)
		if _, err := f.Complete(ctx, "a", fresh); !errors.Is(err, context.Canceled) {
			t.Error("replacement expired with the original")
		}
		expired := callback(t, f, "b")
		time.Sleep(lifetime)
		synctest.Wait()
		if len(f.pending) != 0 {
			t.Error("abandoned attempt was not cleaned up")
		}
		if _, err := f.Complete(ctx, "b", expired); !errors.Is(err, paykoi.ErrInvalidResponse) {
			t.Error("expired state was accepted")
		}
	})
}
