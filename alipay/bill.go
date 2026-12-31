// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipay

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/zhenmakes/paykoi"
)

const billMethod = "alipay.data.dataservice.bill.downloadurl.query"

// BillType selects the activity covered by an Alipay bill.
type BillType string

const (
	TradeBill BillType = "trade"
	FundBill  BillType = "signcustomer"
	// EmptyBillFile is Alipay's explicit indication that the file has no activity.
	EmptyBillFile = "EMPTY_DATA_WITH_BILL_FILE"
)

// BillRequest identifies a completed calendar day or month in UTC+8.
type BillRequest struct {
	Type BillType
	Date string // YYYY-MM-DD or YYYY-MM
}

// BillFile holds sensitive CSV or ZIP data. Only archive it in protected
// storage. The short-lived download URL is never exposed.
type BillFile struct {
	Account  paykoi.AccountRef
	Request  BillRequest
	FileCode string
	Data     []byte `json:"-"`
}

func (BillFile) String() string     { return "alipay.BillFile{redacted}" }
func (b BillFile) GoString() string { return b.String() }

func (b BillRequest) validate(now time.Time) error {
	if b.Type != TradeBill && b.Type != FundBill {
		return fmt.Errorf("%w: expected trade or signcustomer", paykoi.ErrInvalidRequest)
	}
	layout := time.DateOnly
	if len(b.Date) == len("2006-01") {
		layout = "2006-01"
	}
	start, err := time.ParseInLocation(layout, b.Date, chinaTime)
	if err != nil || start.Year() == 0 || start.Format(layout) != b.Date {
		return fmt.Errorf("%w: expected YYYY-MM-DD or YYYY-MM", paykoi.ErrInvalidRequest)
	}
	// Files already archived by the application may predate the API window.
	if !now.IsZero() {
		local := now.In(chinaTime)
		if b.Date >= local.Format(layout) || b.Date < local.AddDate(-6, 0, 0).Format(layout) {
			return fmt.Errorf("%w: expected a completed billing period in the last six years", paykoi.ErrInvalidRequest)
		}
	}
	return nil
}

// DownloadBill obtains and parses a merchant bill without saving it to disk.
func (c *Client) DownloadBill(ctx context.Context, req BillRequest) (paykoi.Statement, error) {
	file, err := c.DownloadBillFile(ctx, req)
	if err != nil {
		return paykoi.Statement{}, err
	}
	return file.Parse(ctx)
}

// DownloadBillFile authenticates the gateway response before using its
// temporary HTTPS URL. The file request never carries gateway credentials.
func (c *Client) DownloadBillFile(ctx context.Context, req BillRequest) (BillFile, error) {
	if err := req.validate(time.Now()); err != nil {
		return BillFile{}, err
	}
	var result struct {
		URL      string `json:"bill_download_url"`
		FileCode string `json:"bill_file_code"`
	}
	biz := map[string]string{"bill_type": string(req.Type), "bill_date": req.Date, "secure": "true"}
	if err := c.call(ctx, billMethod, biz, &result); err != nil {
		return BillFile{}, err
	}
	data, err := c.fetchBill(ctx, result.URL)
	if err != nil {
		return BillFile{}, err
	}
	return BillFile{Account: c.account(), Request: req, FileCode: result.FileCode, Data: data}, nil
}

func (c *Client) fetchBill(ctx context.Context, raw string) ([]byte, error) {
	const host = "dwbillcenter.alipay.com"
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil ||
		(!strings.EqualFold(u.Host, host) && !strings.EqualFold(u.Host, host+":443")) ||
		u.EscapedPath() != "/downloadBillFile.resource" || u.RawQuery == "" || strings.ContainsAny(raw, "#\\ \r\n\t") {
		return nil, fmt.Errorf("%w: invalid Alipay bill location", paykoi.ErrInvalidResponse)
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil || len(q) == 0 {
		return nil, paykoi.ErrInvalidResponse
	}
	for _, field := range []string{"pid", "userId"} {
		// Legacy bill URLs encode userId as the merchant PID followed by
		// 0156. This suffix does not apply to the separate pid parameter.
		id := q.Get(field)
		if q.Has(field) && (len(q[field]) != 1 ||
			(id != c.sellerID && !(field == "userId" && id == c.sellerID+"0156"))) {
			return nil, fmt.Errorf("%w: bill merchant mismatch", paykoi.ErrInvalidResponse)
		}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, paykoi.ErrInvalidResponse
	}
	// Do not resolve redirects, share cookies or re-encode the query string.
	downloader := http.Client{
		Transport: c.httpClient.Transport, Timeout: 60 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	response, err := downloader.Do(request)
	if err != nil {
		return nil, privateTransportError(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: bill download HTTP %d", paykoi.ErrInvalidResponse, response.StatusCode)
	}
	if response.ContentLength > maxBillBytes {
		return nil, errBillSize
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxBillBytes+1))
	if err != nil {
		return nil, privateTransportError(err)
	}
	if len(data) > maxBillBytes {
		return nil, errBillSize
	}
	if len(data) == 0 || (response.ContentLength > 0 && int64(len(data)) != response.ContentLength) {
		return nil, fmt.Errorf("%w: empty or incomplete bill download", paykoi.ErrInvalidResponse)
	}
	return data, nil
}
