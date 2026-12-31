# EPUSDT GMPay 收银台

按 [EPUSDT 商户支付 API](https://epusdt.com/zh/api/payment) 接入，参照 [GMWalletApp/epusdt v2.1.10](https://github.com/GMWalletApp/epusdt/tree/v2.1.10)。当前仅支持 CNY 计价、TRON 网络 USDT 收款，使用 PID 和商户密钥计算 HMAC-SHA256。商户服务无需持有钱包私钥。

## 下单

服务端导入 `github.com/zhenmakes/paykoi` 和 `github.com/zhenmakes/paykoi/epusdt`。使用可信的网关 HTTPS 根地址和对应凭据，禁止由买家指定网关。先保存唯一订单号、商户 PID、密钥版本和人民币金额。

```go
client, err := epusdt.New(epusdt.Config{
    BaseURL: "https://pay.example.com", PID: pid, SecretKey: secretKey,
})
if err != nil {
    return err
}
tx, err := client.CreateTransaction(ctx, paykoi.CreateRequest{
    OrderID: orderID, Subject: "VIP",
    Amount: paykoi.Amount{Currency: paykoi.CNY, Minor: 10000},
    NotifyURL: "https://merchant.example/notify",
    ReturnURL: "https://merchant.example/return",
})
if err != nil {
    return err
}
// 检查 tx.ExpiresAt 并持久化 tx，再将买家引导到 tx.PaymentURL。
```

商户订单号最长 32 个字符。金额单位为分，至少 2 分，示例为 100 元。网关决定有效期，创建时请留空 `ExpiresAt`。`ActualAmount` 是最多六位小数的 USDT 字符串，去掉末尾小数零。按原值保存它和 `ReceiveAddress`，不要用浮点数或本地汇率重算。创建请求超时时先核对原单，避免重复下单。

## 处理支付成功回调

以原订单的商户配置和密钥版本验签。以下代码在 HTTP 处理函数中运行，`settleOnce` 由业务服务实现。

```go
body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
if err != nil {
    w.WriteHeader(http.StatusBadRequest)
    return
}
cb, err := client.VerifyCallback(r.Context(), paykoi.WebhookInput{
    Method: r.Method, Header: r.Header, Body: body,
})
if err != nil {
    w.WriteHeader(http.StatusBadRequest)
    return
}
if err := settleOnce(r.Context(), cb); err != nil {
    w.WriteHeader(http.StatusInternalServerError)
    return
}
w.Header().Set("Content-Type", cb.Ack.ContentType)
w.WriteHeader(cb.Ack.StatusCode)
_, _ = w.Write(cb.Ack.Body)
```

1. `VerifyCallback` 只接受验签通过、PID 匹配、状态为 2、币种为 USDT 且有完整交易哈希的 JSON POST。默认回调没有法币币种和网络字段。若提供签名网络字段，只接受 `tron`。
2. `settleOnce` 在事务中逐项核对 PID、商户订单号 `OrderID`、网关交易号 `TradeID`、人民币金额 `Amount`、USDT 数量 `ActualAmount` 和收款地址 `ReceiveAddress`。收银台可能允许切换网络，建议仅启用 TRON USDT。信息不符或过期的付款留待人工核对。
3. 对商户订单和链上交易哈希 `BlockTransactionID` 做幂等处理。事务提交后回复 HTTP 200 和纯文本 `ok`。相同付款重试应回复相同确认，避免重复发放。勿记录密钥、完整回调或收银台链接。

## 展示支付进度

`client.CheckStatus(ctx, tx.TradeID)` 返回公开状态码。1 等待支付，2 支付成功，3 已过期，4 等待选择网络，5 链上确认中，6 等待人工复核。状态为 5 时提示买家等待，避免重复付款。**公开查单和浏览器回跳只用于展示，不能据此发货或入账。**

运行 `go test -count=1 ./epusdt` 可离线检查官方签名示例、本地模拟下单、查单和回调验签，无需商户账号。
