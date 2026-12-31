# Stripe 托管收银台

[快速开始](../README.md) · [支付模型](payment-models.md) · [接入代码](../stripe/checkout.go) · [事件校验](../stripe/webhook.go)

支持测试和生产环境的单次付款，默认使用测试环境。使用 [Stripe 官方 Go SDK](https://github.com/stripe/stripe-go) v87.3.0，对应 API 版本 `2026-12-16.endive`。收银台由 Stripe 托管，支付方式由账户配置和订单条件决定。此适配器不处理 Connect、订阅扣款、退款或换汇。

## 环境隔离

| 环境 | `stripe.Config` | API 密钥 | 会话编号 | `Account.Environment` |
| --- | --- | --- | --- | --- |
| 测试 | 省略 `Live` 或设置为 `false` | 测试环境的受限密钥或机密密钥 | `cs_test_` | `test` |
| 生产 | `Live: true` | 生产环境的受限密钥或机密密钥 | `cs_live_` | `live` |

环境由服务端显式选择。密钥与环境不一致时，`stripe.New` 返回 `paykoi.ErrInvalidRequest`。请分别从密钥管理服务加载对应环境的 [API 密钥](https://docs.stripe.com/keys)和 Webhook 端点签名密钥。两种环境的签名密钥前缀相同，不能据此前缀判断环境。

生产环境会产生真实交易。上线前请按 [Stripe 上线清单](https://docs.stripe.com/get-started/checklist/go-live)逐项检查。为每次支付保存原账户、环境和密钥版本。切换环境后，旧单查单和验签应继续使用原客户端配置，幂等入账应包含账户与环境。客户端会核对事件、会话及展开的 PaymentIntent 的 `livemode`。环境不匹配时返回错误，业务系统不得据此入账。

## 发起与恢复支付

先在服务端保存订单号、所属账户、金额、币种、有效期和随机幂等键。从密钥管理服务读取有 Checkout Sessions 创建及读取权限的[受限密钥](https://docs.stripe.com/keys/restricted-api-keys)。Webhooks 可选，配置后另需对应环境的端点签名密钥。勿将密钥、签名、完整会话链接或事件原文写入日志。

```go
import (
    "github.com/zhenmakes/paykoi"
    "github.com/zhenmakes/paykoi/stripe"
)
```

以下片段中的 `ctx` 和订单数据由业务服务提供。

```go
client, err := stripe.New(stripe.Config{
    APIKey: testKey, WebhookSecret: endpointSecret,
})
if err != nil {
    return err
}
order := paykoi.CreateRequest{
    OrderID: orderID, Subject: "测试订单",
    Amount: paykoi.Amount{Currency: "USD", Minor: 1299},
    ReturnURL: returnURL, ExpiresAt: deadline,
}
session, err := client.Start(ctx, paykoi.StartRequest{
    Order: order, IdempotencyKey: savedRandomKey,
})
if err != nil {
    return err
}
redirect := session.Next.(paykoi.Redirect)
// 先将 session.SessionID 绑定到原订单，提交成功后才向买家返回 redirect.URL。
```

- `ReturnURL` 同时用于成功和取消，使用 HTTPS，仅测试模式下的本机开发可用回环 HTTP。`NotifyURL` 留空。指定 `ExpiresAt` 时须距创建时间 30 分钟到 24 小时，预留网络延迟。详见[创建 Checkout Session](https://docs.stripe.com/api/checkout/sessions/create)。
- `Amount.Minor` 使用整数最小货币单位，如 USD 1299 表示 12.99 美元，JPY 1299 表示 1299 日元。ISK、UGX 的整单位由适配器转换为渠道格式。可用币种和金额上下限取决于[账户及支付方式](https://docs.stripe.com/currencies)。为按原币种核对，关闭自适应定价。
- 创建请求超时后，使用完全相同的参数和原[幂等键](https://docs.stripe.com/api/idempotent_requests)恢复，禁止直接换键。已保存会话号时使用 `client.Resume(ctx, session.SessionID, order)` 获取同一笔尚未过期的收银台。重开失败时先查单。
- `client.LookupSession(ctx, session.SessionID)` 返回 `PaymentSnapshot`。核对可信账户配置、商户订单号、金额和币种。仅当无错误且 `State == paykoi.PaymentPaid` 时，按 `Ref.PaymentID`（PaymentIntent）幂等入账。`SessionID` 用于查单，`TradeID` 保留给独立交易标识。

## 处理 Webhook

分别为测试环境和生产环境创建端点，并选择与当前 SDK 兼容的快照事件版本。建议订阅 `checkout.session.completed`、`checkout.session.async_payment_succeeded`、`checkout.session.async_payment_failed`、`checkout.session.expired`。接收与[验签](https://docs.stripe.com/webhooks/signature)时保留完整原始字节。

```go
raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
if err != nil {
    w.WriteHeader(http.StatusBadRequest)
    return
}
event, err := client.VerifyCheckoutEvent(r.Context(), paykoi.WebhookInput{
    Method: r.Method, Header: r.Header, Body: raw, ReceivedAt: time.Now(),
})
if err != nil {
    w.WriteHeader(http.StatusBadRequest)
    return
}
// 对照数据库中的会话和订单，重新查询并完成幂等处理后再返回 2xx。
```

签名时间与本机时间允许偏差 5 分钟。无关的已验证事件返回空 `SessionID`。需要统一事件接口时使用 `VerifyEvents`。同一事件可能重复投递，多个事件也可能对应同一笔款项。完成收银台流程后，延迟支付方式仍可能处于待付款状态。按[官方履约指南](https://docs.stripe.com/checkout/fulfillment)核对支付状态，切勿依赖浏览器回跳决定发货。

## 测试

运行 `go test -count=1 ./stripe`。两种环境的自动化测试均使用进程内 HTTP 响应和合成签名，无需 Stripe 账户，不产生真实扣款。真实沙箱联调使用独立测试账户和[官方测试支付方式](https://docs.stripe.com/testing)，检查取消、重开、支付成功、延迟确认及重复事件。
