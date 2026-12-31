# PayKoi

面向 Go 的聚合支付 SDK。按需使用下单、查单、关单、退款、通知验签和账单对账接口。要求 Go 1.25 或以上。核心包只依赖标准库，支付宝适配器使用 `golang.org/x/text` 解码中文账单。

**开发状态**　支付宝直连和服务商均支持普通公钥或证书模式。默认使用沙箱和 V2，V3 与生产环境需分别显式配置。当前仅通过离线测试，尚未完成真实商户沙箱联调和生产验证。

| 接入方式 | 下单入口 | 接入指南 |
| --- | --- | --- |
| 直连商户 | 电脑网站、手机网站、App、当面付扫码和付款码 | [配置与交易示例](docs/alipay.md) |
| 服务商代商户调用 | 当面付扫码和付款码 | [应用授权、令牌刷新和多商户验签](docs/alipay-isv.md) |

两种方式均可查单、关单、退款和查退。配置证书、更新验签公钥或选择网关，请阅读[环境与证书配置](docs/alipay-certificates.md)。服务商授权流程见[单进程示例](examples/alipayisv/flow.go)。

顾客扫码用 `StartQR`，收银员扫顾客的付款码用 `PayBarcode`。后者可能立即扣款。等待顾客确认或通信超时时，请按原订单号查单。参见[付款码支付与交易撤销](docs/alipay-barcode.md)和[收银台查单示例](examples/alipaybarcode/flow.go)。

## Stripe 托管收银台

[Stripe Checkout](docs/stripe.md) 已支持托管式一次性收款、多币种金额、按幂等键创建会话、重开未付款会话、主动查单和 Webhook 验签。使用官方 `stripe-go`，默认使用测试环境。生产环境须显式设置 `Live: true` 并提供对应密钥。两种模式均已通过本地合成测试，尚未使用商户账户联调。

## EPUSDT 收银台

[EPUSDT GMPay](docs/epusdt.md) 支持人民币计价、TRON 网络 USDT 收款。提供签名下单、公开状态查询和支付成功回调验签。仅在验签通过并核对订单、实付数量和收款地址后入账。已通过离线测试，尚未做真实链上联调。

## 运行支付宝直连沙箱示例

1. 在[支付宝开放平台](https://open.alipay.com/)准备沙箱应用、商家 UID 和[沙箱买家账号](https://aipay.alipay.com/article/3725)。在沙箱应用中配置应用公钥。
2. 将沙箱应用私钥和**支付宝公钥**保存在仓库外。前者用于签名，后者用于验签。使用两把不同的 RSA 密钥，至少 2048 位，支持 PEM 或 Base64 DER。
3. 克隆仓库，在仓库根目录执行以下命令。请将示例值替换为沙箱配置。

```sh
export ALIPAY_APP_ID='沙箱应用的 AppID'
export ALIPAY_SELLER_ID='沙箱商家 UID'
export ALIPAY_PRIVATE_KEY_FILE='/path/to/app-private.pem'
export ALIPAY_PUBLIC_KEY_FILE='/path/to/alipay-public.pem'
export ALIPAY_PROTOCOL='v2'
go run ./examples/alipay
```

打开[本地示例](http://127.0.0.1:8185)，使用沙箱买家完成 1 元支付，回到原窗口查单。确认付款后可申请一笔 0.10 元退款并查退。重复点击沿用同一退款请求号。要测试关单，请重启示例生成新订单，在交易已创建且未付款时操作。示例订单保存在内存中，有效期 15 分钟。`ALIPAY_PROTOCOL` 可选 `v2` 或 `v3`，仅影响服务端交易接口。

示例固定使用沙箱。使用证书时，保留应用私钥文件，取消 `ALIPAY_PUBLIC_KEY_FILE`，设置以下三个路径，再运行 `go run ./examples/alipay`。

```sh
unset ALIPAY_PUBLIC_KEY_FILE
export ALIPAY_APP_CERT_FILE='/path/to/appPublicCert.crt'
export ALIPAY_PUBLIC_CERT_FILE='/path/to/alipayPublicCert.crt'
export ALIPAY_ROOT_CERT_FILE='/path/to/alipayRootCert.crt'
```

## 在 Go 应用中直连

```sh
go get github.com/zhenmakes/paykoi/alipay
```

导入 `github.com/zhenmakes/paykoi` 和 `github.com/zhenmakes/paykoi/alipay`。下面的变量来自应用的配置和订单记录。

```go
client, err := alipay.New(alipay.Config{
    AppID: appID, SellerID: sellerID,
    PrivateKey: appPrivateKey, AlipayPublicKey: alipayPublicKey,
})
if err != nil {
    return err
}
checkout, err := client.Create(ctx, paykoi.CreateRequest{
    OrderID: orderID, Subject: "测试订单",
    Amount: paykoi.Amount{Minor: 100, Currency: paykoi.CNY},
    NotifyURL: notifyURL, ReturnURL: returnURL,
    ExpiresAt: time.Now().Add(15 * time.Minute),
})
if err != nil {
    return err
}
http.Redirect(w, r, checkout.RedirectURL, http.StatusSeeOther)
return nil
```

| 接口 | 支付宝实现 | 调用方职责 |
| --- | --- | --- |
| `Creator` | [电脑网站支付](https://aipay.alipay.com/docs/vibe-pay/ai-web-app-payment-qianyi/api-list/alipay-trade-page-pay.html) | 先保存订单、商户和价格快照。金额为整数分，重复发起沿用原商户订单号 |
| `Querier` | [交易查询](https://aipay.alipay.com/docs/vibe-pay/ai-web-app-payment-qianyi/api-list/alipay-trade-query.html) | 调用 `client.Query(ctx, orderID)`。超时或验签失败时保留结果未知状态 |
| `EventVerifier` | [异步通知](https://aipay.alipay.com/docs/vibe-pay/ai-web-app-payment-qianyi/api-list/async-notify-verify.html) | 限制请求大小，交给 `client.VerifyEvents` 验签，按支付、退款、待核对事件分别处理。旧接口 `VerifyNotify` 只接收支付通知 |
| `Closer` | 关闭未付交易 | 发生支付与关单并发时重新核对 |
| `BarcodePayer` | 付款码支付 | 付款码只提交一次，按原订单号确认交易结果 |
| `Canceler` | 撤销结果不明的交易 | 先查单。撤销可能关闭交易或退回款项，按实际动作核账 |
| `Refunder`、`RefundLookup` | 全额或分次退款、单笔查退 | 先保存商户退款请求号，重试必须复用。区分累计退款额和本次金额 |

交易通知地址需能从公网访问。SDK 要求交易通知中的 `app_id` 和 `seller_id` 都与配置一致。缺少商家字段时可以主动查单。浏览器回跳只用于展示进度。订阅变更等应用网关消息使用独立入口 `client.Messages()`。

查单与支付通知应共用同一个入账流程。新接口检查 `PaymentSnapshot.State == paykoi.PaymentPaid`，兼容接口检查 `Payment.Status == paykoi.StatusPaid`。核对错误、商户订单号、金额、币种和退款历史，按渠道交易号去重。在事务中保证每笔订单只发放一次权益，异常或逾期交易留待核对。通知处理成功后回复纯文本 `success`。请勿记录完整回调、跳转链接或密钥。

## 账单与对账

直连商户和已授权的服务商均可使用 `client.DownloadBill` 获取交易或资金日账单、月账单。`paykoi.Reconcile` 将账单与同一账户、账期的本地流水逐笔比较。差异报告只引用输入记录的位置，应用决定如何复核。详见[账单下载与对账](docs/alipay-bills.md)。

运行[离线示例](examples/alipaybill/main.go)可查看两笔匹配记录、一笔退款金额差异和一笔本地缺单，无需商户凭据。

```sh
go run ./examples/alipaybill
```

## 验证和路线图

```sh
go test -count=1 ./...
go vet ./...
```

测试使用临时生成的密钥、进程内 HTTP 响应和自造账单，无需商户账号。后续计划覆盖支付宝沙箱联调、商户账单格式验证、Stripe 沙箱联调、易支付、微信支付 V3、PayPal 和订阅管理。

## 模型设计草案

从[支付模型](docs/payment-models.md)了解支付单、收银台、交易和退款的关系。[通知与事件](docs/events.md)说明如何处理交易回调与应用网关消息。[SDK 调研与验收用例](docs/design-review.md)对照 Java、Go 和 PHP 生态的实现，包含分次退款与乱序通知示例。

## License

PayKoi is a Go payment SDK. The [Stripe adapter](docs/stripe.md) supports one-time hosted Checkout, multiple currencies, session recovery, status lookup and verified webhooks. Test mode is the default. Live payments require `Live: true` and a matching live key. Direct Alipay merchants can use desktop, mobile web and app checkout. The [ISV integration](docs/alipay-isv.md) supports merchant authorization and token refresh. Both modes support QR checkout, [customer-presented barcode payments and explicit reversals](docs/alipay-barcode.md), queries, closing unpaid trades, refunds, verified notifications and [statement reconciliation](docs/alipay-bills.md). [Environment and certificate configuration](docs/alipay-certificates.md) covers explicit production selection, RSA public keys and certificate rotation. The default is sandbox V2. Live merchant validation is pending.

Licensed under [Apache License 2.0](LICENSE).
