// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipay

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zhenmakes/paykoi"
	"golang.org/x/text/encoding/simplifiedchinese"
)

// Resource limits apply to the entire statement, including split CSV files.
const (
	maxBillBytes    = 32 << 20
	maxBillExpanded = 64 << 20
	maxBillEntries  = 64
	maxBillRows     = 200000
)

var errBillSize = fmt.Errorf("%w: bill exceeds size or entry limit", paykoi.ErrInvalidResponse)

// Parse reads a ZIP or plain CSV entirely in memory. For an offline file,
// supply the expected account and period from a trusted source. Parsing
// alone does not authenticate a file supplied by the caller.
func (b BillFile) Parse(ctx context.Context) (paykoi.Statement, error) {
	if err := ctx.Err(); err != nil {
		return paykoi.Statement{}, err
	}
	if err := b.Request.validate(time.Time{}); err != nil {
		return paykoi.Statement{}, err
	}
	a := b.Account
	if a.Provider != "alipay" || (a.Environment != string(Sandbox) && a.Environment != string(Production)) ||
		!accountID.MatchString(a.AppID) || !accountID.MatchString(a.MerchantID) || a.SubMerchantID != "" ||
		(a.AuthorizedAppID != "" && !accountID.MatchString(a.AuthorizedAppID)) {
		return paykoi.Statement{}, fmt.Errorf("%w: invalid Alipay bill account", paykoi.ErrInvalidRequest)
	}
	if len(b.Data) > maxBillBytes {
		return paykoi.Statement{}, errBillSize
	}
	out := paykoi.Statement{Account: a, Period: b.Request.Date, Type: paykoi.TradeStatement}
	if b.Request.Type == FundBill {
		out.Type = paykoi.FundStatement
	}
	details := 0
	consume := func(raw []byte) error {
		data, err := billUTF8(raw)
		if err != nil {
			return err
		}
		lines, err := parseBillCSV(ctx, data, b.Request, a.MerchantID, maxBillRows-len(out.Lines))
		if errors.Is(err, errBillSummary) {
			return nil
		}
		if err != nil {
			return err
		}
		details++
		out.Lines = append(out.Lines, lines...)
		return nil
	}
	var err error
	if bytes.HasPrefix(b.Data, []byte("PK")) {
		err = readBillZIP(ctx, b.Data, consume)
	} else {
		err = consume(b.Data)
	}
	if err != nil {
		return paykoi.Statement{}, err
	}
	if details == 0 || (b.FileCode == EmptyBillFile && len(out.Lines) > 0) {
		return paykoi.Statement{}, fmt.Errorf("%w: missing or inconsistent bill details", paykoi.ErrInvalidResponse)
	}
	return out, nil
}

func billUTF8(data []byte) ([]byte, error) {
	if utf8.Valid(data) {
		return bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")), nil
	}
	// GB18030 also covers GBK. Do not allow silent character replacement
	// to modify transaction identifiers or monetary fields.
	decoded, err := simplifiedchinese.GB18030.NewDecoder().Bytes(data)
	if err != nil || bytes.ContainsRune(decoded, utf8.RuneError) {
		return nil, fmt.Errorf("%w: unsupported bill encoding", paykoi.ErrInvalidResponse)
	}
	return decoded, nil
}

func readBillZIP(ctx context.Context, raw []byte, consume func([]byte) error) error {
	invalid := fmt.Errorf("%w: damaged or unsupported bill ZIP", paykoi.ErrInvalidResponse)
	z, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return invalid
	}
	if len(z.File) > maxBillEntries {
		return errBillSize
	}
	remaining := int64(maxBillExpanded)
	seen := make(map[string]bool)
	for _, entry := range z.File {
		if err := ctx.Err(); err != nil {
			return err
		}
		nameBytes, err := billUTF8([]byte(entry.Name))
		if err != nil {
			return invalid
		}
		name := strings.ToLower(string(nameBytes))
		if entry.FileInfo().IsDir() {
			continue
		}
		if !entry.Mode().IsRegular() || entry.Flags&1 != 0 || strings.ContainsAny(name, "\\\x00") ||
			path.IsAbs(name) || path.Clean(name) != name || strings.HasPrefix(name, "../") || seen[name] {
			return invalid
		}
		seen[name] = true
		base := path.Base(name)
		if !strings.HasSuffix(base, ".csv") || strings.Contains(base, "汇总") || strings.Contains(base, "说明") || strings.Contains(base, "summary") {
			continue
		}
		if entry.UncompressedSize64 > uint64(remaining) {
			return errBillSize
		}
		f, err := entry.Open()
		if err != nil {
			return invalid
		}
		data, err := io.ReadAll(io.LimitReader(f, remaining+1))
		closeErr := f.Close()
		if err != nil || closeErr != nil || uint64(len(data)) != entry.UncompressedSize64 {
			return invalid
		}
		remaining -= int64(len(data))
		if remaining < 0 {
			return errBillSize
		}
		if err := consume(data); err != nil {
			return err
		}
	}
	return nil
}
