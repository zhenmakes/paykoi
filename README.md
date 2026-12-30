# PayKoi

面向 Go 的聚合支付 SDK。通过独立的下单、查单和通知验签接口接入支付渠道，可直接嵌入 Go 应用。当前实现只依赖标准库，要求 Go 1.25 或以上。

**开发状态**　首个渠道为支付宝电脑网站支付沙箱。已实现本地签名、主动查单和异步通知验签，有离线自动化测试。尚未完成商户沙箱联调，暂不支持生产收款、退款或关单。

## 运行示例

1. 在[支付宝开放平台](https://open.alipay.com/)准备沙箱应用、商家 UID 和[沙箱买家账号](https://aipay.alipay.com/article/3725)。在沙箱应用中配置应用公钥。
2. 将沙箱应用私钥和**支付宝公钥**保存在仓库外。前者用于签名，后者用于验签。使用两把不同的 RSA 密钥，至少 2048 位，支持 PEM 或 Base64 DER。
3. 克隆仓库，在仓库根目录执行以下命令。请将示例值替换为沙箱配置。

```sh
export ALIPAY_APP_ID='沙箱应用的 AppID'
export ALIPAY_SELLER_ID='沙箱商家 UID'
export ALIPAY_PRIVATE_KEY_FILE='/path/to/app-private.pem'
export ALIPAY_PUBLIC_KEY_FILE='/path/to/alipay-public.pem'
go run ./examples/alipay
```

打开 [本地示例](http://127.0.0.1:8185)，在新窗口使用沙箱买家完成 1 元测试支付，回到原窗口查询结果。示例每次启动创建一个内存订单，有效期 15 分钟，只演示跳转和主动查单。可以用 `Ctrl+C` 结束运行。

## 在 Go 应用中使用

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
| `NotifyVerifier` | [异步通知](https://aipay.alipay.com/docs/vibe-pay/ai-web-app-payment-qianyi/api-list/async-notify-verify.html) | 检查 POST 表单格式、限制请求大小，成功执行 `r.ParseForm()` 后传入 `client.VerifyNotify(r.PostForm)` |

通知地址需能从公网访问。SDK 要求通知中的 `app_id` 和 `seller_id` 都与配置一致。缺少商家字段时可以主动查单。浏览器回跳只用于展示进度。

查单与通知应共用同一个入账流程。检查错误和 `paykoi.StatusPaid`，匹配商户订单号、金额和币种，按渠道交易号去重。在事务中保证每笔订单只发放一次权益，异常或逾期交易留待核对。通知处理成功后回复纯文本 `success`。请勿记录完整回调、跳转链接或密钥。

## 验证和路线图

```sh
go test -count=1 ./...
go vet ./...
```

测试使用临时生成的密钥和进程内 HTTP 响应，无需商户账号。后续计划覆盖支付宝沙箱联调、Stripe Checkout、易支付、微信支付 V3、PayPal，以及按渠道能力扩展退款、关单、订阅和对账。

## License

PayKoi is a Go SDK for integrating multiple payment providers. The first adapter targets Alipay's desktop website payment sandbox. It supports checkout URLs, signed transaction queries and verification of asynchronous notifications.

Licensed under [Apache License 2.0](LICENSE).
